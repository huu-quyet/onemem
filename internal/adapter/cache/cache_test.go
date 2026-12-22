package cache

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/usecase/assemble"
)

func TestEmbeddingKey(t *testing.T) {
	c5 := EmbeddingKey("t1", "m1", 1024, "query", "p1", 3, "hash")
	for _, want := range []string{"t:t1", ":e:m1", ":d:1024", ":r:query", ":pv:p1", ":g:3", ":ch:hash"} {
		if !strings.Contains(c5, want) {
			t.Fatalf("C5 key %q missing %q", c5, want)
		}
	}
	if EmbeddingKey("t1", "m1", 1024, "query", "p1", 3, "hash") == EmbeddingKey("t1", "m1", 1024, "doc", "p1", 3, "hash") {
		t.Fatal("C5 must separate query and document inputs")
	}
}

func TestLRUHitExpiryAndPrefixDelete(t *testing.T) {
	ctx := context.Background()
	c := NewLRU(2)
	if _, ok, _ := c.Get(ctx, "a"); ok {
		t.Fatal("unexpected hit")
	}
	_ = c.Put(ctx, "t:1:a", []byte("one"), time.Minute)
	_ = c.Put(ctx, "t:2:b", []byte("two"), time.Minute)
	if v, ok, _ := c.Get(ctx, "t:1:a"); !ok || string(v) != "one" {
		t.Fatalf("hit = %v %q", ok, v)
	}
	n, _ := c.DeletePrefix(ctx, "t:1:")
	if n != 1 {
		t.Fatalf("deleted %d, want 1", n)
	}
	if _, ok, _ := c.Get(ctx, "t:1:a"); ok {
		t.Fatal("entry survived prefix delete")
	}
	if _, ok, _ := c.Get(ctx, "t:2:b"); !ok {
		t.Fatal("other tenant was deleted")
	}

	_ = c.Put(ctx, "short", []byte("x"), time.Millisecond)
	time.Sleep(10 * time.Millisecond)
	if _, ok, _ := c.Get(ctx, "short"); ok {
		t.Fatal("expired entry still hits")
	}
}

func TestBboltPersistsAndPrefixDelete(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	c, err := NewBbolt(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Put(ctx, "t:1:a", []byte("value"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewBbolt(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if v, ok, _ := reopened.Get(ctx, "t:1:a"); !ok || string(v) != "value" {
		t.Fatalf("persisted hit = %v %q", ok, v)
	}
	_ = reopened.Put(ctx, "t:2:b", []byte("other"), time.Minute)
	if n, _ := reopened.DeletePrefix(ctx, "t:1:"); n != 1 {
		t.Fatalf("deleted %d, want 1", n)
	}
	if _, ok, _ := reopened.Get(ctx, "t:2:b"); !ok {
		t.Fatal("delete prefix removed another tenant")
	}
}

func TestNewDriverChain(t *testing.T) {
	if _, err := New("redis", ""); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("redis must fail with a clear message, got %v", err)
	}
	c, err := New("auto", "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Stats().Driver != "lru" {
		t.Fatalf("auto without dir = %s, want lru", c.Stats().Driver)
	}

	dir := t.TempDir()
	c2, err := New("auto", dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if !strings.Contains(c2.Stats().Driver, "bbolt") {
		t.Fatalf("auto with dir = %s, want bbolt first", c2.Stats().Driver)
	}
	if _, err := New("bbolt", ""); err == nil {
		t.Fatal("bbolt without dir must fail")
	}
}

func TestNopNeverPanics(t *testing.T) {
	ctx := context.Background()
	c := NewNop()
	if _, ok, _ := c.Get(ctx, "x"); ok {
		t.Fatal("nop hit")
	}
	_ = c.Put(ctx, "x", []byte("v"), time.Second)
	_ = c.Delete(ctx, "x")
	if n, _ := c.DeletePrefix(ctx, "x"); n != 0 {
		t.Fatal("nop deleted")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if c.Stats().Driver != "none" {
		t.Fatalf("driver = %s", c.Stats().Driver)
	}
}

func TestColdRendererCachesPerKey(t *testing.T) {
	ctx := context.Background()
	c := NewLRU(0)
	r := NewColdRenderer(c)
	calls := 0
	render := func(context.Context) ([]assemble.Block, error) {
		calls++
		return []assemble.Block{{ID: assemble.BlockProfile, Content: "hello", Tokens: 1}}, nil
	}
	if _, hit, err := r.Render(ctx, "epoch-1", render); err != nil || hit {
		t.Fatalf("first render hit=%v err=%v", hit, err)
	}
	if _, hit, err := r.Render(ctx, "epoch-1", render); err != nil || !hit {
		t.Fatalf("second render hit=%v err=%v", hit, err)
	}
	if calls != 1 {
		t.Fatalf("render called %d times, want 1", calls)
	}
	if _, _, err := r.Render(ctx, "epoch-2", render); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("new epoch should miss, calls=%d", calls)
	}
}

func TestCacheDirDefault(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "cache")
	c, err := NewBbolt(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
}
