package audit

import (
	"encoding/json"
	"testing"
	"time"
)

func build(t *testing.T, tenant string, n int) []Row {
	t.Helper()
	prev := Genesis(tenant)
	rows := make([]Row, 0, n)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i := 1; i <= n; i++ {
		r := Row{
			Seq: int64(i), TenantID: tenant, ActorType: "user", ActorID: "u1",
			Action: "memory.write", TargetType: "event", TargetID: "e1",
			Detail: json.RawMessage(`{"b":2,"a":1}`), At: at.Add(time.Duration(i) * time.Second),
			PrevHash: prev,
		}
		h, err := Hash(r)
		if err != nil {
			t.Fatalf("hash row %d: %v", i, err)
		}
		r.Hash = h
		prev = h
		rows = append(rows, r)
	}
	return rows
}

func TestVerifyAcceptsIntactChain(t *testing.T) {
	const tenant = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"
	rows := build(t, tenant, 3)
	head, brk := Verify(tenant, rows)
	if brk != nil {
		t.Fatalf("unexpected break: %+v", brk)
	}
	if head != rows[len(rows)-1].Hash {
		t.Fatalf("head = %s, want last hash %s", head, rows[len(rows)-1].Hash)
	}
}

func TestVerifyDetectsModifiedRow(t *testing.T) {
	const tenant = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"
	rows := build(t, tenant, 3)
	rows[1].ActorID = "mallory"
	_, brk := Verify(tenant, rows)
	if brk == nil || brk.Seq != 2 {
		t.Fatalf("break = %+v, want seq 2", brk)
	}
}

func TestVerifyDetectsDeletedRow(t *testing.T) {
	const tenant = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"
	rows := build(t, tenant, 3)
	_, brk := Verify(tenant, rows[1:])
	if brk == nil || brk.Seq != 2 {
		t.Fatalf("break = %+v, want seq 2", brk)
	}
}

func TestVerifyDetectsReorderedRows(t *testing.T) {
	const tenant = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"
	rows := build(t, tenant, 3)
	rows[1], rows[2] = rows[2], rows[1]
	_, brk := Verify(tenant, rows)
	if brk == nil || brk.Seq != 3 {
		t.Fatalf("break = %+v, want seq 3", brk)
	}
}

func TestVerifyBindsChainToTenant(t *testing.T) {
	rows := build(t, "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02", 2)
	_, brk := Verify("00000000-0000-0000-0000-000000000001", rows)
	if brk == nil {
		t.Fatal("chain from another tenant verified")
	}
}

func TestCanonicalDetailIgnoresKeyOrder(t *testing.T) {
	a, err := CanonicalDetail(json.RawMessage(`{"b":2,"a":{"d":4,"c":3}}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := CanonicalDetail(json.RawMessage("{\"a\": {\"c\": 3, \"d\": 4},\"b\": 2}"))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatalf("canonical forms differ: %s vs %s", a, b)
	}
	if string(a) != `{"a":{"c":3,"d":4},"b":2}` {
		t.Fatalf("unexpected canonical form: %s", a)
	}
}

func TestCanonicalDetailEmptyIsNull(t *testing.T) {
	got, err := CanonicalDetail(nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "null" {
		t.Fatalf("got %s, want null", got)
	}
	if _, err := CanonicalDetail(json.RawMessage(`{"a":1} {"b":2}`)); err == nil {
		t.Fatal("expected trailing data error")
	}
}
