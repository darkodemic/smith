package collect

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"os"
	"path/filepath"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/ops"
)

// CacheEntry is what the cache knows about one file version.
type CacheEntry struct {
	Size      int64  `json:"size"`
	ModTimeNS int64  `json:"mtime_ns"`
	CTimeNS   int64  `json:"ctime_ns,omitempty"`
	Inode     uint64 `json:"inode,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
}

// Cache maps resolved file paths to their last known hash, so that a check
// on every lifecycle command hashes only files that changed. It also keeps
// the revision last published from this device.
type Cache struct {
	Revision string                `json:"revision,omitempty"`
	Entries  map[string]CacheEntry `json:"entries"`
}

// NewCache returns an empty cache.
func NewCache() *Cache { return &Cache{Entries: map[string]CacheEntry{}} }

func (c *Cache) lookup(real string, key CacheEntry) (string, bool) {
	if c == nil {
		return "", false
	}
	e, ok := c.Entries[real]
	if !ok || e.SHA256 == "" || e.Size != key.Size || e.ModTimeNS != key.ModTimeNS || e.Inode != key.Inode || e.CTimeNS != key.CTimeNS {
		return "", false
	}
	return e.SHA256, true
}

func (c *Cache) put(real string, key CacheEntry, sum string) {
	key.SHA256 = sum
	c.Entries[real] = key
}

// LoadCache reads a cache file; a missing or unreadable file is an empty
// cache, because the cache only saves work.
func LoadCache(p string) *Cache {
	data, err := os.ReadFile(p)
	if err != nil {
		return NewCache()
	}
	var c Cache
	if json.Unmarshal(data, &c) != nil || c.Entries == nil {
		return NewCache()
	}
	return &c
}

// Save writes the cache atomically, private to the operator.
func (c *Cache) Save(p string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "cannot create "+filepath.Dir(p))
	}
	data, err := json.Marshal(c)
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "setup cache is not serializable")
	}
	return atomicfile.Write(p, data, 0o600)
}

type hasher struct{ h hash.Hash }

func newHasher() *hasher                      { return &hasher{h: sha256.New()} }
func (h *hasher) Write(p []byte) (int, error) { return h.h.Write(p) }
func (h *hasher) sum() string                 { return hex.EncodeToString(h.h.Sum(nil)) }
