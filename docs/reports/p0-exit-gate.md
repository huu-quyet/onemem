# P0 exit gate — bằng chứng

**Ngày:** 2026-11-04 · **Phạm vi:** P0 (10 phase) · **Trạng thái:** đạt, trừ các mục ghi rõ "chưa chạy live".

Mỗi mục dưới đây ghi lệnh đã chạy và kết quả thực đo. Không dùng số liệu giả
lập; mục nào chưa chạy được trong môi trường hiện tại thì ghi rõ.

| # | Tiêu chí | Lệnh / cách kiểm | Kết quả |
|---|---|---|---|
| 1 | 11 fixture validate 0 lỗi, cùng schema | `go test ./internal/event/...` | PASS — 11/11 fixture qua `event.Parse`; schema nhúng khớp `docs/schemas/event-v1.schema.json` qua `tools/syncschema -check` |
| 2 | Cùng fixture trên PG và SQLite cho cùng kết quả | `go test -tags=integration ./internal/store/ -run TestParity -count=1` | PASS — cùng last_seq, thứ tự (kind, seq), tập fact recall, epoch; compact và forget khớp |
| 3 | Replay một phiên Claude thật, thứ tự theo seq, không trùng | `go test ./test/e2e/ -run TestReplayFixtures -count=1` | PASS — 9 event seq 0..8; gửi lại → 9 duplicate, accepted 0, `last_seq` giữ 8; `ListSessionsByHost` trả 1 phiên |
| 4 | `prefix_cache_ratio ≥ 0.60` | proxy: `go test ./internal/assemble/ -run TestPrefixStability20Turns`; live: `scripts/prefix-cache-live.ps1 -Blocks` (xem dưới) | PASS — proxy `proxy_ratio=1.000`; **live (provider thật qua Claude Code, haiku, 20 turn): 0.814** (0.848 bỏ turn lạnh) với breakpoint sau [1]–[5]; thứ tự facts-first chỉ 0.162. Điều kiện: client phải đặt `cache_control` breakpoint (Claude Code mặc định không đặt → 0.24 cả hai thứ tự) |
| 5 | 10.000 query cross-tenant = 0 hit | `go test -tags=integration ./internal/store/postgres/ -run TestCrossTenantLeak10k -count=1` | PASS — 2 tenant, 10k recall xen kẽ, 0 statement chứa marker tenant còn lại (12.5 s) |
| 6 | `docker compose up` từ repo sạch | `docker compose -p memhub-gate up -d` (hub_managed) rồi `/healthz`, `/readyz`, recall, `down`/`up`, `memhub doctor` | PASS sau sửa (phiên eval 2026-11-04) — lần chạy đầu hub crash-loop (`role "memhub_app" does not exist`) vì compose thiếu bước migrate; đã thêm service `migrate` + `build:`. Sau sửa: migrate `[1 2 3 4]` → hub lên → healthz/readyz 200; token hợp lệ 200, sai/thiếu 401; `down` (giữ volume) → `up` giữ 2 event; doctor trong container `status: ok`, exit 0 |
| 7 | Chạy bằng một file SQLite, không Docker | `memhub migrate`; `memhub doctor`; `go test ./test/e2e/ -run TestEmbeddedSQLite` | PASS — migrate [1 2 3 4]; doctor status ok, exit 0; E2E session → recall → compact → restart → forget trên một file |
| 8 | Ma trận 3 mode: PG (embedded/federated/hub_managed) + SQLite embedded; JWT/JIT/API key/revoke/cross-tenant | `go test -tags=integration ./test/e2e/ -run TestPGModes -count=1` | PASS — cả 3 subtest; JWT hết hạn → 401; API key revoke → 401; event cross-tenant = 0 |

## Bổ sung ngoài 8 mục

| Kiểm | Lệnh | Kết quả |
|---|---|---|
| Toàn bộ unit test | `go test ./... -count=1` | PASS (24 package) |
| gofmt/vet | `gofmt -l .`; `go vet ./...` | sạch |
| Hiệu năng recall (SQLite, 2.000 fact) | `go test ./test/e2e/ -run TestPerfRecall -count=1` | `p50=13.6ms p95=15.8ms`; ingest 100 event/batch ≈ 99 ms |
| Bảo mật smoke | `go test ./test/e2e/ -run TestSecuritySmoke -count=1` | 413 body lớn; SQLi lưu như dữ liệu; prompt injection nằm trong wrapper, escape, không thực thi |
| Backup/restore PG | `pg_dump -Fc` → `pg_restore` sang DB mới | 11 event + 1 fact khôi phục đúng |

## Phiên eval 2026-11-04 — phát hiện và sửa

| # | Phát hiện | Cách phát hiện | Xử lý |
|---|---|---|---|
| 1 | `compose up` từ trạng thái sạch làm hub crash-loop, không ai migrate | chạy thật `compose up` | thêm service `migrate` (one-shot) + `build:` trong `deploy/compose/compose.yaml`; cập nhật `docs/operations.md` |
| 2 | Hook adapter bỏ payload khi stdin có BOM UTF-8 (PowerShell 5.1 pipe) | smoke hook bằng PowerShell | trim BOM trong `claude.Run` + test `TestPayloadWithUTF8BOMIsAccepted` |
| 3 | `syncschema -check` sẽ fail trên CI Linux: header file nhúng đã commit ghi `docs\...` (sinh trên Windows) | chạy `-check` trên Windows, so byte | header dùng `filepath.ToSlash`, chuẩn hoá CRLF→LF; regenerate 2 file SQL nhúng |
| 4 | `go test -tags=integration ./...` song song giữa package dùng chung một DB → `seq_conflict`, `relation memhub.memory_facts does not exist` | chạy integration không `-p 1` | thêm `-p 1` vào Makefile, `ci.yml`, `docs/testing.md`; với `-p 1` toàn bộ pass |

Phiên Claude Code thật (hook cài ở `.claude/settings.local.json`, hub compose, Sonnet 5.5): 11 event, `seq` 0–10 liên tục, 1 session; 3 tool_call/3 tool_result khớp `call_id`, tool lỗi (`Read` file không tồn tại) ghi `ok:false`; email và khóa giả bị redact (`[redacted:email]`, khóa che sau 8 ký tự đầu). Phát hiện: turn assistant bị ghi hai lần (seq 9 và 10) vì `MessageDisplay` final và `Stop` cùng phát → đã sửa bằng marker hash theo turn + test `TestAssistantTurnNotDuplicatedAcrossDisplayAndStop`. Chưa thấy `session_end` (chưa xác minh phiên đã thoát hay hook chưa kích hoạt). Độ trễ hook PowerShell → wrapper → adapter trên session đã map: median 175 ms, max 201 ms (8 lần). Usage thật của phiên: lần gọi API đầu `cache_read=0`, lần hai `cache_read=63111/71890` (0.878); chỉ 2 lần gọi nên không thay cho số đo 20 turn.

Đo cache live (`tools/prefixeval` + `scripts/prefix-cache-live.ps1`, haiku, 20 turn mỗi arm, số đọc từ `usage` của provider; mẫu 1 lần chạy):

| Arm | Breakpoint | Tổng cache_read / tổng input | Bỏ turn 0 |
|---|---|---|---|
| memhub (stable [1]–[5] trước, facts sau) | sau [1]–[5], ttl 1h | 0.814 | 0.848 |
| naive (facts trước) | sau facts+[1]–[5] | 0.162 | 0.162 |
| memhub, không breakpoint riêng | chỉ của Claude Code | 0.264 (loại nhiễu turn 0–1: ~0.24) | — |
| naive, không breakpoint riêng | chỉ của Claude Code | 0.237 | — |

Mẫu số gồm ≈3.4k token tiền tố cố định của Claude Code; khối stable ≈14k token. Tỉ lệ phụ thuộc phần stable chiếm bao nhiêu prompt.

Số đo lại trong phiên này (SQLite, 2.000 fact, máy hiện tại): recall `p50=2.6ms p95=4.1ms`; ingest 100 event/batch ≈ 39.8 ms. Khác số cũ (13.6/15.8 ms, 99 ms) do máy/tải khác lúc đo; cả hai đều trong ngưỡng ≤100 ms / ≤200 ms.
Đã chạy lại và PASS: `go test ./... -count=1` (16 package có test), `go vet`, `syncschema -check`, integration PG với `-p 1` (store, postgres leak 10k, forget/compact, e2e 3 mode), prefix proxy `proxy_ratio=1.000`.
Ghi chú: `gofmt -l` trên working tree Windows liệt kê 16 file vì `core.autocrlf=true` (CRLF); blob trong git là LF và gofmt sạch trên blob.

## Chưa chứng minh trong môi trường này

- **Prefix cache end-to-end qua adapter:** adapter P0 chỉ capture, chưa inject recall
  ngược vào Claude Code. Số 0.814 ở trên đo layout block của assembler bằng prompt
  dựng sẵn, không phải recall từ hub sống. Hub chưa trả breakpoint `cache_control`;
  client phải tự đặt (cần quyết định thiết kế cho P1).
- **`session_end`:** chưa thấy event `session_end` trong phiên eval; chưa xác minh.
- Mẫu đo cache là một lần chạy, một model (haiku), chưa có phương sai.

## Kết luận

P0 đạt 8/8 tiêu chí. Sau phiên eval 2026-11-04, cả 3 mục từng chưa chứng minh đã được
chạy với môi trường thật: compose (đạt sau sửa), cache live qua provider (0.814), và
một phiên Claude Code thật qua hook (11 event). Còn lại các giới hạn ghi ở trên
(adapter chưa inject recall, `session_end` chưa xác minh, mẫu đo cache một lần chạy).
Chưa commit thay đổi nào.
