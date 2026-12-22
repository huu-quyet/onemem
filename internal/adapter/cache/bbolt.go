package cache

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

var bucketName = []byte("cache")

type bboltCache struct {
	counters
	db *bolt.DB
}

// NewBbolt opens (or creates) the persistent cache under dir/cache.db.
func NewBbolt(dir string) (Cache, error) {
	if dir == "" {
		return nil, errors.New("bbolt cache requires a directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(filepath.Join(dir, "cache.db"), 0o600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		return nil, err
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		_, err := tx.CreateBucketIfNotExists(bucketName)
		return err
	}); err != nil {
		db.Close()
		return nil, err
	}
	return &bboltCache{counters: counters{driver: "bbolt"}, db: db}, nil
}

// encodeValue stores an 8-byte expiry (unix nanos, 0 = no expiry) + payload.
func encodeValue(expires int64, payload []byte) []byte {
	buf := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint64(buf[:8], uint64(expires))
	copy(buf[8:], payload)
	return buf
}

func decodeValue(raw []byte) (int64, []byte, bool) {
	if len(raw) < 8 {
		return 0, nil, false
	}
	return int64(binary.BigEndian.Uint64(raw[:8])), raw[8:], true
}

func (c *bboltCache) Get(_ context.Context, key string) ([]byte, bool, error) {
	var payload []byte
	found := false
	err := c.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bucketName).Get([]byte(key))
		if raw == nil {
			return nil
		}
		expires, value, ok := decodeValue(raw)
		if !ok {
			return nil
		}
		if expires > 0 && time.Now().UnixNano() > expires {
			return nil
		}
		payload = append([]byte(nil), value...)
		found = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if !found {
		c.misses.Add(1)
		return nil, false, nil
	}
	c.hits.Add(1)
	return payload, true, nil
}

func (c *bboltCache) Put(_ context.Context, key string, value []byte, ttl time.Duration) error {
	var expires int64
	if ttl > 0 {
		expires = time.Now().Add(jitter(ttl)).UnixNano()
	}
	err := c.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketName).Put([]byte(key), encodeValue(expires, value))
	})
	if err == nil {
		c.sets.Add(1)
	}
	return err
}

func (c *bboltCache) Delete(_ context.Context, key string) error {
	return c.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketName).Delete([]byte(key))
	})
}

func (c *bboltCache) DeletePrefix(_ context.Context, prefix string) (int, error) {
	n := 0
	err := c.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketName)
		cur := b.Cursor()
		start := []byte(prefix)
		for k, _ := cur.Seek(start); k != nil && strings.HasPrefix(string(k), prefix); k, _ = cur.Next() {
			if err := cur.Delete(); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	c.deletes.Add(int64(n))
	return n, nil
}

func (c *bboltCache) Close() error { return c.db.Close() }
