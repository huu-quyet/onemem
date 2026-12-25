package cache

import (
	"context"
	"fmt"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func openBbolt(t *testing.T) (*bboltCache, func() int) {
	t.Helper()
	c, err := NewBbolt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	b := c.(*bboltCache)
	return b, func() (n int) {
		if err := b.db.View(func(tx *bolt.Tx) error {
			return tx.Bucket(bucketName).ForEach(func(_, _ []byte) error { n++; return nil })
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
}

func TestSweepDeletesExpiredEntries(t *testing.T) {
	c, count := openBbolt(t)
	ctx := context.Background()
	for i := range 50 {
		if err := c.Put(ctx, fmt.Sprintf("t:a:%d", i), []byte("forgotten text"), time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Put(ctx, "t:a:long", []byte("v"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := c.Put(ctx, "t:a:forever", []byte("v"), 0); err != nil {
		t.Fatal(err)
	}
	n, err := c.sweep(time.Now().Add(5 * time.Minute))
	if err != nil || n != 50 || count() != 2 {
		t.Fatalf("swept %d, %d left, %v", n, count(), err)
	}
}

func TestDeletePrefixLeavesNothingBehind(t *testing.T) {
	c, count := openBbolt(t)
	if err := c.db.Update(func(tx *bolt.Tx) error {
		for i := range 5000 {
			if err := tx.Bucket(bucketName).Put(fmt.Appendf(nil, "t:b:%05d", i), encodeValue(0, make([]byte, 700))); err != nil {
				return err
			}
		}
		return tx.Bucket(bucketName).Put([]byte("t:c:1"), encodeValue(0, []byte("v")))
	}); err != nil {
		t.Fatal(err)
	}
	n, err := c.DeletePrefix(context.Background(), "t:b:")
	if err != nil || n != 5000 || count() != 1 {
		t.Fatalf("deleted %d, %d left, %v", n, count(), err)
	}
}
