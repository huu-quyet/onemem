package fts

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestTerms(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"question vi", "Làm sao để deploy pay-gate lên server?", []string{"deploy", "pay", "gate", "server"}},
		{"question en", "How is SQLite configured for search?", []string{"sqlite", "configured", "search"}},
		{"punctuation", "PostgreSQL 16, pgvector; FTS5!", []string{"postgresql", "16", "pgvector", "fts5"}},
		{"diacritics kept", "Triển khai", []string{"triển", "khai"}},
		{"single letters dropped", "a b c deploy", []string{"deploy"}},
		{"dedupe", "Deploy deploy DEPLOY", []string{"deploy"}},
		{"empty", "   ...   ", []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Terms(tc.in); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Terms(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestTermsCap(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&b, "term%02d ", i)
	}
	in := b.String()
	if got := Terms(in); len(got) != MaxTerms {
		t.Fatalf("got %d terms, want %d", len(got), MaxTerms)
	}
}

func TestQueryBuilders(t *testing.T) {
	terms := []string{"deploy", "mem", "hub"}
	if got, want := PGQuery(terms, false), "deploy & mem & hub"; got != want {
		t.Fatalf("PGQuery all = %q, want %q", got, want)
	}
	if got, want := PGQuery(terms, true), "deploy | mem | hub"; got != want {
		t.Fatalf("PGQuery any = %q, want %q", got, want)
	}
}
