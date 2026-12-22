# P0 code review — đối chiếu spec

**Ngày:** 2026-11-04 · **Phạm vi:** toàn bộ P0 so với `docs/` (api, configuration, operations, memory-model, context-pipeline) và acceptance `docs/testing.md` §16.
**Phương pháp:** đọc code + spec, đối chiếu từng endpoint/CLI/doctor check. Cột "Trạng thái" cập nhật sau khi sửa (2026-11-04): mỗi mục đã có test hoặc sửa doc tương ứng.

## Kết luận

Luồng ghi, cô lập tenant, forget/compact, 3 mode định danh và adapter đã chạy đúng ở mức test. Phần chưa hoàn thiện nằm ở **hợp đồng API so với api.md**, **policy plane phía server**, **CLI vận hành** (`policy`, `stats`) và **doctor**. 13 phát hiện, 0 lỗ hổng cô lập tenant. **Cả 13 đã xử lý**; còn một quyết định mở (candidate writer, xem cuối báo cáo).

## Phát hiện

| # | Mức | Vị trí | Vấn đề | Bằng chứng | Trạng thái |
|---|---|---|---|---|---|
| 1 | Cao | `internal/httpserver/governance.go:66` | Request `compact` mẫu trong api.md §5 có `"mode":"summary"` nhưng struct không có field `Mode` + `DisallowUnknownFields` ⇒ 400 | `compactRequest` chỉ có `SessionID`, `TargetTokens` | Đã sửa — `TestCompactModeAndForgetReceipt` |
| 2 | Cao | `internal/cli/root.go:37` | Thiếu `memhub policy apply/show` và `memhub stats` (operations §7.3, configuration §5.1) | `AddCommand` không có hai lệnh | Đã sửa — `memhub policy`, `memhub stats` (+ test PG/SQLite) |
| 3 | Cao | `internal/cli/serve.go:40`, `httpserver/server.go:22` | Server dùng **một policy toàn process** đọc từ file; không đọc `tenant_policies`. Spec: policy server nằm ở `tenant_policies`, "file is not read at serve" | `policy.Load(cfg.PolicyFile)`; không có truy vấn `tenant_policies` trong `internal/` | Đã sửa — `policy.Resolver` đọc `tenant_policies` theo tenant, TTL 5 s; `TestPolicyChangeMissesColdCache`, `TestTenantPolicyApplyShowAndIsolation` |
| 4 | Cao | `internal/httpserver/handlers.go:221-232` | Recall bỏ qua `filters.valid_at`, `filters.tags`; `store.Query` không có field tương ứng; item thiếu `valid_to` | `q := store.Query{Text, Limit, MinConfidence, Kinds}` | Đã sửa — `valid_at`, `valid_to`; `tags` ⇒ degraded `tags_unsupported` (facts không có cột tags); storetest `valid_at` |
| 5 | Trung bình | `handlers.go:212-219` | `budget_tokens` < 1024 được chấp nhận (spec: 1.024–28.000, ngoài khoảng ⇒ 400) | chỉ kiểm `< 0` | Đã sửa — `TestRecallRejectsOutOfContractRequests` |
| 6 | Trung bình | `handlers.go:266-285` | `include_context` chỉ dựng từ facts: không có profile ([4]); `kinds` mặc định `["fact","profile"]` nhưng không bao giờ trả profile. `ActiveProfile` chỉ được `export` gọi | grep `ActiveProfile` | Đã sửa — `TestRecallReturnsActiveProfileInItemsAndContext` |
| 7 | Trung bình | `internal/httpserver/ops.go:30` | `/readyz` luôn trả `schema:"ok"`, `auth:"ok"` cứng; `cache` in tên driver thay vì trạng thái (`ok`/`degraded`) | literal map | Đã sửa — `TestReadyzReportsStaleSchema` |
| 8 | Trung bình | `governance.go:56-61` | `forget` trả `cache_purged` là số, `purge_pending` là `0`; spec là boolean | `"purge_pending": 0` | Đã sửa — boolean |
| 9 | Trung bình | `governance.go`, `httpserver/` | `Idempotency-Key` (forget/compact, TTL 24h, `409 idempotency_conflict`) chưa có; schema cũng chưa có bảng lưu | grep `Idempotency` chỉ ra `event/errors.go` | Đã sửa — migration 0005 + `idempotent` middleware; `TestCompactIdempotencyKey`, storetest "idempotency keys" (PG+SQLite) |
| 10 | Trung bình | `internal/doctor/doctor.go` | Thiếu check: `tenant_policies` row + hash, FTS của PG, FK/branch CHECK của SQLite, clock skew thật (đang `OK` cứng), JWKS reachability thật (đang WARN), policy file validate, `storage.dir` ghi được | đọc `checkSQLite`/`checkPostgres`, dòng 79 | Đã sửa — `extra_checks.go` + test SQLite/PG |
| 11 | Thấp | `handlers.go:76-81` | Mã lỗi JSON hỏng là `invalid_json`; api.md §1.3 dùng `invalid_request` | `writeError(... "invalid_json" ...)` | Đã sửa — `invalid_request` |
| 12 | Thấp | `internal/assemble/assemble.go:214-219` | `renderProcedure` có hai nhánh `break` trùng điều kiện (nhánh đầu thừa) | đọc code | Đã sửa |
| 13 | Trung bình | `CloseFactsBySession` (store.go, sqlite/postgres `facts.go`) | Hàm chết, logic sai, nằm trong interface `Store`; forget đóng fact theo cách khác | không có caller ngoài định nghĩa | Đã xóa khỏi interface và hai backend |

## Lệch tài liệu, không phải lỗi code

- `/v1/events` trả `accepted`/`duplicates` là **mảng** `{event_id, seq}` (adapter dùng `seq` để đối soát); api.md §2 ghi là **số**. Giữ code, sửa doc.
- Fact chỉ được chiếu (projection) từ event `note`; không có đường nào ghi `memory_candidates`. Một phiên Claude Code thật chỉ phát `turn`/`tool_*`, nên recall trên phiên đó trả `items: []` trừ khi có `note`. `capture.extract_enabled` mặc định `true` nhưng chưa có writer (memory-model §7: "P0 may only write candidates").

## Không phải phát hiện (đã kiểm)

- Cô lập tenant: scope lấy từ credential, `tenant_mismatch` kiểm cả events và recall; leak 10k pass.
- 28 bảng PG khớp acceptance; RLS check của doctor loại đúng 5 bảng identity/meta.
- History block [6] cắt theo bản mới nhất: nằm sau [1]–[5] nên không phá prefix ổn định.

## Câu hỏi mở (đã chọn mặc định trong plan, đổi được)

1. `mode:"truncate"` của compact: plan chọn từ chối `400 invalid_request` + ghi doc là P1 (không có đặc tả hành vi).
2. Ghi candidate (tier-1 regex, không tự nâng thành fact): **đã quyết định hoãn sang P2** (2026-11-04, người dùng xác nhận). Lý do: tài liệu viết "P0 *may* only write candidates", candidate không bao giờ được recall trong P0 (consolidator là P2), nên writer không đổi kết quả recall nào; nó chỉ làm bảng `memory_candidates` phình lên với `extract_enabled=true` mặc định mà chưa có API duyệt/xóa. Nếu muốn có sớm: writer thuần (`internal/extract`, hàm từ events → candidates) + `InsertCandidates` ở hai store, ~1 phase.
3. `/v1/recall` có trả vị trí `cache_control` breakpoint hay không: để P1 (cần thiết kế adapter inject trước).
