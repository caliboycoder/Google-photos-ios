package librarycopy

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	backend "app/backend"
)

// Item is one file to copy. The library can list the same file several times; those
// entries are one item with several media keys.
type Item struct {
	ID        string   `json:"id"` // Hex SHA-1 of the file, or "key-<media key>".
	MediaKeys []string `json:"keys"`
	Name      string   `json:"name"`
	Size      int64    `json:"size"` // Of a Live Photo: still and video together.
	Taken     int64    `json:"taken"`
	SHA1      []byte   `json:"sha1,omitempty"`
	Video     bool     `json:"video,omitempty"`
	Motion    bool     `json:"motion,omitempty"`
	Archived  bool     `json:"archived,omitempty"`
	Located   bool     `json:"located,omitempty"`
	Latitude  float64  `json:"lat,omitempty"`
	Longitude float64  `json:"lon,omitempty"`
}

type Library struct {
	Account string    `json:"account"`
	Scanned time.Time `json:"scanned"`
	// Entries Google listed, and those of them in the trash (not copied).
	Listed  int    `json:"listed"`
	Trashed int    `json:"trashed"`
	Items   []Item `json:"items"` // Unique files, oldest first.
}

// Scan reads the whole source library.
func Scan(ctx context.Context, source Source, account string, progress func(listed int)) (*Library, error) {
	library := &Library{Account: account, Scanned: time.Now()}
	index := map[string]int{}
	err := source.List(ctx, func(entry backend.GunshotLibraryItem) {
		library.Listed++
		progress(library.Listed)
		if entry.Trashed {
			library.Trashed++
			return
		}
		// The second listed hash is the one of the stored file.
		sum := entry.Hashes["second"]
		id := "key-" + entry.MediaKey
		if sum != nil {
			id = hex.EncodeToString(sum)
		}
		if i, ok := index[id]; ok {
			item := &library.Items[i]
			item.MediaKeys = append(item.MediaKeys, entry.MediaKey)
			item.Motion = item.Motion || entry.Motion
			item.Size = max(item.Size, entry.Size)
			item.Archived = item.Archived && entry.Archived
			if !item.Located && entry.Location {
				item.Located, item.Latitude, item.Longitude = true, entry.Latitude, entry.Longitude
			}
			return
		}
		index[id] = len(library.Items)
		library.Items = append(library.Items, Item{ID: id, MediaKeys: []string{entry.MediaKey}, Name: entry.Name,
			Size: entry.Size, Taken: entry.Taken, SHA1: sum, Video: entry.Video, Motion: entry.Motion,
			Archived: entry.Archived, Located: entry.Location, Latitude: entry.Latitude, Longitude: entry.Longitude})
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(library.Items, func(a, b Item) int {
		switch {
		case a.Taken < b.Taken:
			return -1
		case a.Taken > b.Taken:
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return library, nil
}

// Totals counts the unique files.
func (l *Library) Totals() (photos, videos, live, archived int, size int64) {
	for _, item := range l.Items {
		switch {
		case item.Video:
			videos++
		case item.Motion:
			live++
		default:
			photos++
		}
		if item.Archived {
			archived++
		}
		size += item.Size
	}
	return
}

// Save writes the library so that it is read from Google once.
func (l *Library) Save(path string) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", b, 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func LoadLibrary(path string) (*Library, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var l Library
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// Ledger remembers, in one append-only file per account, what that account has.
type Ledger struct {
	mu   sync.Mutex
	path string
	done map[string]bool
}

func OpenLedger(path string) (*Ledger, error) {
	ledger := &Ledger{path: path, done: map[string]bool{}}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return ledger, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			ledger.done[line] = true
		}
	}
	return ledger, scanner.Err()
}

func (l *Ledger) Has(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.done[id]
}

func (l *Ledger) Add(id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done[id] {
		return nil
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(id + "\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		l.done[id] = true
	}
	return err
}

// FailedLast moves the items that failed before behind the others, keeping the order.
func FailedLast(items []Item, failed *Ledger) {
	slices.SortStableFunc(items, func(a, b Item) int {
		switch x, y := failed.Has(a.ID), failed.Has(b.ID); {
		case x == y:
			return 0
		case x:
			return 1
		}
		return -1
	})
}
