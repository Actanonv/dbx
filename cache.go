package dbx

import (
	"container/list"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/uptrace/bun"
)

var (
	// ErrCacheClosed is returned when an operation is attempted on a closed Cache.
	ErrCacheClosed = errors.New("cache is closed")
	// ErrDatabaseNotFound is returned when a requested database key does not exist in the Cache.
	ErrDatabaseNotFound = errors.New("database not found in cache")
	// ErrDatabaseOpenFailed is returned when opening a database fails across concurrent waiting goroutines.
	ErrDatabaseOpenFailed = errors.New("database failed to open in another goroutine")
)

type entry struct {
	name     string
	db       *bun.DB
	refs     int           // Active in-flight operations holding this handle
	evicted  bool          // True if removed from cache lookup
	lastUsed time.Time
	elem     *list.Element // Pointer to node in LRU list
}

type openCall struct {
	done chan struct{}
	db   *bun.DB
	err  error
}

// Cache manages a thread-safe pool of database connections with automatic background cleanup
// of inactive connections, singleflight per-key locking, and LRU capacity bounds.
type Cache struct {
	mu               sync.Mutex
	cache            map[string]*entry
	opening          map[string]*openCall
	order            *list.List
	capacity         int
	quit             chan struct{}
	closeOnce        sync.Once
	inactiveDuration time.Duration
}

// CacheOption is a functional option for configuring Cache instances.
type CacheOption func(c *Cache)

// WithCapacity sets a maximum capacity for active database connections in the cache.
// When capacity is exceeded, the least recently used unpinned connection (refs == 0) is evicted.
// If capacity <= 0 (default), capacity is unbounded.
func WithCapacity(capacity int) CacheOption {
	return func(c *Cache) {
		c.capacity = capacity
	}
}

// NewCache creates and starts a new connection cache.
// Inactive database connections that have not been accessed for longer than
// inactiveDuration are automatically closed and evicted.
func NewCache(inactiveDuration time.Duration, opts ...CacheOption) *Cache {
	c := &Cache{
		mu:               sync.Mutex{},
		cache:            make(map[string]*entry),
		opening:          make(map[string]*openCall),
		order:            list.New(),
		quit:             make(chan struct{}),
		inactiveDuration: inactiveDuration,
	}

	for _, opt := range opts {
		opt(c)
	}

	go c.Cleanup()

	return c
}

// Has checks if a database with the given name is currently active in the cache without updating its last accessed time.
// Returns the *bun.DB instance if found, or nil if not present or if the cache is closed.
func (c *Cache) Has(name string) *bun.DB {
	c.mu.Lock()
	defer c.mu.Unlock()

	select {
	case <-c.quit:
		return nil
	default:
	}

	ent, found := c.cache[name]
	if !found {
		return nil
	}
	return ent.db
}

// Get retrieves an existing database connection from the cache and updates its last accessed time and LRU position.
// Returns ErrDatabaseNotFound if the connection is not currently in the cache.
func (c *Cache) Get(name string) (db *bun.DB, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	select {
	case <-c.quit:
		return nil, ErrCacheClosed
	default:
	}

	ent, found := c.cache[name]
	if !found {
		return nil, fmt.Errorf("%w: %s", ErrDatabaseNotFound, name)
	}

	ent.lastUsed = time.Now()
	if ent.elem != nil {
		c.order.MoveToFront(ent.elem)
	}
	return ent.db, nil
}

// Use executes fn against the cached database. It pins the connection for the duration
// of fn, guaranteeing that Cleanup, Delete, and capacity eviction will not close the underlying
// database while fn is executing.
func (c *Cache) Use(name string, fn func(db *bun.DB) error, openOptions ...OpenOptFn) error {
	db, release, err := c.acquire(name, true, openOptions...)
	if err != nil {
		return err
	}
	defer release()

	return fn(db)
}

// WithDB is an alias for Use.
func (c *Cache) WithDB(name string, fn func(db *bun.DB) error, openOptions ...OpenOptFn) error {
	return c.Use(name, fn, openOptions...)
}

// Acquire pins a database connection in memory and returns a release function.
// The returned release function MUST be invoked (typically via defer) to release the pin.
func (c *Cache) Acquire(name string, openOptions ...OpenOptFn) (*bun.DB, func(), error) {
	return c.acquire(name, true, openOptions...)
}

// GetOrOpen retrieves an existing database connection from the cache, or opens and caches
// a new connection using OpenDB if not already present.
// It uses per-key singleflight locking so that concurrent requests for the same database name only
// open the database once.
func (c *Cache) GetOrOpen(name string, openOptions ...OpenOptFn) (db *bun.DB, err error) {
	db, _, err = c.acquire(name, false, openOptions...)
	return db, err
}

func (c *Cache) acquire(name string, pin bool, openOptions ...OpenOptFn) (*bun.DB, func(), error) {
	c.mu.Lock()
	select {
	case <-c.quit:
		c.mu.Unlock()
		return nil, nil, ErrCacheClosed
	default:
	}

	// 1. Cache hit
	if ent, found := c.cache[name]; found {
		ent.lastUsed = time.Now()
		if ent.elem != nil {
			c.order.MoveToFront(ent.elem)
		}
		if pin {
			ent.refs++
			c.mu.Unlock()
			return ent.db, c.makeReleaseFunc(ent), nil
		}
		c.mu.Unlock()
		return ent.db, nil, nil
	}

	// 2. Thundering herd singleflight check
	call, isOpening := c.opening[name]
	if isOpening {
		c.mu.Unlock()
		select {
		case <-call.done:
		case <-c.quit:
			return nil, nil, fmt.Errorf("%w while waiting for database %s", ErrCacheClosed, name)
		}

		c.mu.Lock()
		defer c.mu.Unlock()

		select {
		case <-c.quit:
			return nil, nil, ErrCacheClosed
		default:
		}

		if call.err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrDatabaseOpenFailed, call.err)
		}

		if ent, found := c.cache[name]; found {
			ent.lastUsed = time.Now()
			if ent.elem != nil {
				c.order.MoveToFront(ent.elem)
			}
			if pin {
				ent.refs++
				return ent.db, c.makeReleaseFunc(ent), nil
			}
			return ent.db, nil, nil
		}
		return nil, nil, fmt.Errorf("%w: %s", ErrDatabaseOpenFailed, name)
	}

	// 3. This goroutine performs the opening
	call = &openCall{done: make(chan struct{})}
	c.opening[name] = call
	c.mu.Unlock()

	db, err := OpenDB(name, openOptions...)

	c.mu.Lock()
	defer c.mu.Unlock()

	call.db = db
	call.err = err
	delete(c.opening, name)
	close(call.done)

	if err != nil {
		return nil, nil, err
	}

	select {
	case <-c.quit:
		if db != nil {
			_ = db.Close()
		}
		return nil, nil, fmt.Errorf("%w during opening", ErrCacheClosed)
	default:
	}

	// Evict least recently used unpinned connection if over capacity
	if c.capacity > 0 && c.order.Len() >= c.capacity {
		c.evictOldestUnpinned()
	}

	ent := &entry{
		name:     name,
		db:       db,
		lastUsed: time.Now(),
	}
	if pin {
		ent.refs = 1
	}

	ent.elem = c.order.PushFront(ent)
	c.cache[name] = ent

	if pin {
		return db, c.makeReleaseFunc(ent), nil
	}
	return db, nil, nil
}

func (c *Cache) makeReleaseFunc(ent *entry) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()

			ent.refs--
			if ent.evicted && ent.refs == 0 {
				go func(db *bun.DB) {
					if err := db.Close(); err != nil {
						slog.Error("sqlDB.Close() on deferred eviction", "err", err.Error())
					}
				}(ent.db)
			}
		})
	}
}

// evictOldestUnpinned scans from the back of the LRU list for a database with 0 active references.
// Must be called while holding c.mu.
func (c *Cache) evictOldestUnpinned() {
	for elem := c.order.Back(); elem != nil; elem = elem.Prev() {
		ent := elem.Value.(*entry)
		if ent.refs == 0 {
			c.order.Remove(elem)
			delete(c.cache, ent.name)
			ent.evicted = true

			go func(db *bun.DB) {
				if err := db.Close(); err != nil {
					slog.Error("sqlDB.Close() on LRU capacity eviction", "err", err.Error())
				}
			}(ent.db)
			return
		}
	}
	// If all active handles are pinned (high concurrency spike), temporary capacity overflow is permitted.
}

// Set manually stores a bun.DB instance in the cache.
// Returns false if the key already exists or if the cache is closed.
func (c *Cache) Set(name string, db *bun.DB) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	select {
	case <-c.quit:
		return false
	default:
	}

	if _, found := c.cache[name]; found {
		return false
	}

	if c.capacity > 0 && c.order.Len() >= c.capacity {
		c.evictOldestUnpinned()
	}

	ent := &entry{
		name:     name,
		db:       db,
		lastUsed: time.Now(),
	}
	ent.elem = c.order.PushFront(ent)
	c.cache[name] = ent
	return true
}

// Delete closes and removes a specific database connection from the cache.
// If active operations are currently running on the handle (refs > 0), physical closing
// is deferred until all operations finish.
// Returns ErrCacheClosed if the cache is closed, or nil if deleted or not found.
func (c *Cache) Delete(name string) error {
	c.mu.Lock()
	select {
	case <-c.quit:
		c.mu.Unlock()
		return ErrCacheClosed
	default:
	}

	ent, found := c.cache[name]
	if !found {
		c.mu.Unlock()
		return nil
	}

	delete(c.cache, name)
	if ent.elem != nil {
		c.order.Remove(ent.elem)
	}
	ent.evicted = true

	var immediateClose *bun.DB
	if ent.refs == 0 {
		immediateClose = ent.db
	}
	c.mu.Unlock()

	if immediateClose != nil {
		return immediateClose.Close()
	}
	return nil
}

// Close gracefully closes all open database connections in the cache and stops the cleanup goroutine.
func (c *Cache) Close() error {
	c.closeOnce.Do(func() {
		close(c.quit)

		c.mu.Lock()
		dbs := make([]*bun.DB, 0, len(c.cache))
		for _, ent := range c.cache {
			if ent.db != nil {
				ent.evicted = true
				dbs = append(dbs, ent.db)
			}
		}
		// Clear maps and list
		c.cache = make(map[string]*entry)
		c.order.Init()
		c.mu.Unlock()

		// Close databases outside the lock
		for _, db := range dbs {
			if err := db.Close(); err != nil {
				slog.Error("sqlDB.Close() on shutdown", "err", err.Error())
			}
		}
	})
	return nil
}

// Cleanup runs a background loop to evict connections that have exceeded the inactive duration.
func (c *Cache) Cleanup() {
	// Use 1/10th of inactiveDuration for ticker, but at least 1 second and at most 1 minute
	tickDuration := c.inactiveDuration / 10
	if tickDuration < time.Second {
		tickDuration = time.Second
	}
	if tickDuration > time.Minute {
		tickDuration = time.Minute
	}

	ticker := time.NewTicker(tickDuration)
	defer ticker.Stop()

	for {
		select {
		case <-c.quit:
			return
		case <-ticker.C:
			c.mu.Lock()
			var toClose []struct {
				name string
				db   *bun.DB
			}

			now := time.Now()
			for name, ent := range c.cache {
				if now.Sub(ent.lastUsed) > c.inactiveDuration {
					delete(c.cache, name)
					if ent.elem != nil {
						c.order.Remove(ent.elem)
					}
					ent.evicted = true

					if ent.refs == 0 {
						toClose = append(toClose, struct {
							name string
							db   *bun.DB
						}{name, ent.db})
					}
				}
			}
			c.mu.Unlock()

			// Close outside the lock to avoid HOL blocking
			for _, item := range toClose {
				if item.db != nil {
					if err := item.db.Close(); err != nil {
						slog.Error("sqlDB.Close() during cleanup", "name", item.name, "err", err.Error())
					}
				}
			}
		}
	}
}
