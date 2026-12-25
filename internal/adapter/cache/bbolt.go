package cache

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"
)

var bucketName = []byte("cache")

// sweepEvery is how often expired entries are deleted. Get only hides them, and
// a hidden entry still holds memory text on disk.
const sweepEvery = time.Minute

type bboltCache struct {
	counters
	db   *bolt.DB
	stop chan struct{}
	done chan struct{}
}

// NewBbolt opens (or creates) the persistent cache under dir/cache.db.
func NewBbolt(dir string) (Cache, error) {
	if dir == "" {
		return nil, errors.New("bbolt cache requires a directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "cache.db")
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 2 * time.Second})
	if errors.Is(err, bolterrors.ErrTimeout) {
		return nil, fmt.Errorf("cache %s is in use by another OneMem server; give this one its own ONEMEM_CACHE_DIR", path)
	}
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
	c := &bboltCache{counters: counters{driver: "bbolt"}, db: db, stop: make(chan struct{}), done: make(chan struct{})}
	go c.sweepLoop()
	return c, nil
}

func (c *bboltCache) sweepLoop() {
	defer close(c.done)
	tick := time.NewTicker(sweepEvery)
	defer tick.Stop()
	for {
		// Once at start too: entries also expire while the process is down.
		if _, err := c.sweep(time.Now()); err != nil {
			slog.Warn("cache sweep failed", "err", err)
		}
		select {
		case <-c.stop:
			return
		case <-tick.C:
		}
	}
}

// sweep deletes what expired before now and returns how many entries that was.
func (c *bboltCache) sweep(now time.Time) (int, error) {
	return c.deleteWhere(nil, func(raw []byte) bool {
		expires, _, ok := decodeValue(raw)
		return !ok || expires > 0 && now.UnixNano() > expires
	})
}

// deleteWhere deletes the entries under prefix that match. The keys are
// collected first, because deleting while a bbolt cursor moves can skip some.
func (c *bboltCache) deleteWhere(prefix []byte, match func(raw []byte) bool) (int, error) {
	var keys [][]byte
	if err := c.db.View(func(tx *bolt.Tx) error {
		cur := tx.Bucket(bucketName).Cursor()
		for k, v := cur.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = cur.Next() {
			if match(v) {
				keys = append(keys, bytes.Clone(k))
			}
		}
		return nil
	}); err != nil || len(keys) == 0 {
		return 0, err
	}
	n := 0
	err := c.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketName)
		for _, k := range keys {
			// The entry may have been written again since it was collected.
			if v := b.Get(k); v == nil || !match(v) {
				continue
			}
			if err := b.Delete(k); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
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
	n, err := c.deleteWhere([]byte(prefix), func([]byte) bool { return true })
	if err != nil {
		return 0, err
	}
	c.deletes.Add(int64(n))
	return n, nil
}

func (c *bboltCache) Close() error {
	close(c.stop)
	<-c.done
	return c.db.Close()
}
