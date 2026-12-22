package domain

import "testing"

func TestFactEntities(t *testing.T) {
	const tn, us = "t", "u"
	got := FactEntities(tn, us, "Project  Atlas", "PostgreSQL")
	if len(got) != 2 || got[0].Name != "Project Atlas" || got[0].Role != "subject" || got[1].Role != "object" {
		t.Fatalf("unexpected entities: %+v", got)
	}
	// Same name, other case, other fact: one node.
	again := FactEntities(tn, us, "postgresql", "")
	if len(again) != 1 || again[0].ID != got[1].ID {
		t.Fatalf("case-folded names must share an id: %+v vs %+v", again, got[1])
	}
	// Tenants and users never share a node.
	if FactEntities("other", us, "PostgreSQL", "")[0].ID == got[1].ID {
		t.Fatal("entity id leaked across tenants")
	}
	// Self references and long values are not entities.
	if n := len(FactEntities(tn, us, "the user", "prefers short answers with code examples and no small talk")); n != 0 {
		t.Fatalf("want no entities, got %d", n)
	}
	if n := len(FactEntities(tn, us, "Tôi", "Đà Nẵng")); n != 1 {
		t.Fatalf("want only the place, got %d", n)
	}
}
