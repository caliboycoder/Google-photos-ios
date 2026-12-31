// Package librarycopy copies one Google Photos library to other accounts (from the Mac
// tool and from the app): each
// file is downloaded once from the source, checked against Google's fingerprint, uploaded
// to the accounts that lack it through the Pixel profile, and deleted here.
package librarycopy

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	backend "app/backend"
)

// Source reads the library the copies come from. Nothing in it changes.
type Source interface {
	List(context.Context, func(backend.GunshotLibraryItem)) error
	DownloadLinks(context.Context, string) ([]backend.GunshotDownloadLink, error)
	Download(context.Context, string, io.Writer, int64, func(int64, int64)) (int64, error)
}

// Target is an account that receives copies.
type Target interface {
	Has(context.Context, []byte) (bool, error)
	Upload(context.Context, []string) error
}

type Account struct {
	Name   string // Email.
	Target Target
	Done   *Ledger
}

// Variables so that tests do not wait.
var (
	RetryDelay  = 5 * time.Second
	maxAttempts = 3
)

const (
	// FailureLimit stops a run after this many items in a row failed: Google may be
	// limiting the accounts, or a sign-in stopped working.
	FailureLimit = 10
	mainLinks    = 4
	liveVideo    = "1.5.5.2.5" // Where the download reply holds a Live Photo's video.
	spareSpace   = 2 << 30
)

// Result is what happened to one item.
type Result struct {
	Item Item
	// Copied and Had list the accounts it was uploaded to and those that already had it.
	Copied, Had []string
	Bytes       int64 // Downloaded.
	Note        string
	Err         error
}

type Copier struct {
	Source   Source
	Accounts []Account
	Work     string // Folder for the file being copied; emptied afterwards.
	Parallel int
	// Location writes coordinates into a video that has none; it reports whether it did.
	Location  func(ctx context.Context, path string, latitude, longitude float64) (bool, error)
	FreeSpace func() (int64, error)
	Report    func(Result) // Called for every finished item, one at a time.
	// Gate, when set, blocks until copying is allowed and returns the context for one
	// item; interrupted reports that the item was cut off, so it is tried again and does
	// not count as a failure.
	Gate func(context.Context) (item context.Context, interrupted func() bool, done func())
}

func (c *Copier) gated(ctx context.Context, item Item) Result {
	if c.Gate == nil {
		return c.one(ctx, item)
	}
	for {
		itemContext, interrupted, done := c.Gate(ctx)
		result := c.one(itemContext, item)
		again := result.Err != nil && ctx.Err() == nil && interrupted()
		done()
		if !again {
			return result
		}
	}
}

// Pending keeps the items at least one account does not have yet.
func (c *Copier) Pending(items []Item) []Item {
	var pending []Item
	for _, item := range items {
		if slices.ContainsFunc(c.Accounts, func(a Account) bool { return !a.Done.Has(item.ID) }) {
			pending = append(pending, item)
		}
	}
	return pending
}

var errStopped = errors.New("stopped after too many failures in a row")

// Run copies items and returns when they are done, ctx ends, or too many fail in a row.
func (c *Copier) Run(ctx context.Context, items []Item) error {
	if err := os.RemoveAll(c.Work); err != nil {
		return err
	}
	if err := os.MkdirAll(c.Work, 0700); err != nil {
		return err
	}
	defer os.RemoveAll(c.Work)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	queue := make(chan Item)
	var mu sync.Mutex
	failures := 0
	var wg sync.WaitGroup
	for range max(c.Parallel, 1) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range queue {
				result := c.gated(ctx, item)
				if ctx.Err() != nil && result.Err != nil {
					continue // Stopping: not a failure of this item.
				}
				mu.Lock()
				if result.Err != nil {
					failures++
				} else {
					failures = 0
				}
				c.Report(result)
				if failures >= FailureLimit {
					cancel(errStopped)
				}
				mu.Unlock()
			}
		}()
	}
feed:
	for _, item := range items {
		select {
		case queue <- item:
		case <-ctx.Done():
			break feed
		}
	}
	close(queue)
	wg.Wait()
	return context.Cause(ctx)
}

// retry runs f until it succeeds, a few times.
func retry(ctx context.Context, f func() error) error {
	for attempt := 1; ; attempt++ {
		err := f()
		if err == nil || attempt >= maxAttempts || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(attempt) * RetryDelay):
		}
	}
}

func (c *Copier) has(ctx context.Context, a Account, sum []byte) (found bool, err error) {
	err = retry(ctx, func() error {
		found, err = a.Target.Has(ctx, sum)
		return err
	})
	return found, err
}

// missing drops the accounts that already hold sum, remembering that in their ledger.
func (c *Copier) missing(ctx context.Context, accounts []Account, item Item, sum []byte, result *Result) ([]Account, error) {
	var need []Account
	for _, a := range accounts {
		found, err := c.has(ctx, a, sum)
		if err != nil {
			return nil, fmt.Errorf("checking %s: %w", a.Name, err)
		}
		if !found {
			need = append(need, a)
			continue
		}
		if err := a.Done.Add(item.ID); err != nil {
			return nil, err
		}
		result.Had = append(result.Had, a.Name)
	}
	return need, nil
}

func (c *Copier) one(ctx context.Context, item Item) (result Result) {
	result.Item = item
	var need []Account
	for _, a := range c.Accounts {
		if !a.Done.Has(item.ID) {
			need = append(need, a)
		}
	}
	// A Live Photo is looked up only by its still, so having that does not prove the
	// video is there: the upload settles it.
	if item.SHA1 != nil && !item.Motion {
		if need, result.Err = c.missing(ctx, need, item, item.SHA1, &result); result.Err != nil {
			return result
		}
	}
	if len(need) == 0 || ctx.Err() != nil {
		result.Err = ctx.Err()
		return result
	}
	if c.FreeSpace != nil {
		if free, err := c.FreeSpace(); err == nil && free < 2*item.Size+spareSpace {
			result.Err = errors.New("not enough free space")
			return result
		}
	}
	dir, err := os.MkdirTemp(c.Work, "item-")
	if err != nil {
		result.Err = err
		return result
	}
	defer os.RemoveAll(dir)
	var files []string
	result.Err = retry(ctx, func() error {
		files, result.Bytes, err = c.fetch(ctx, item, dir)
		return err
	})
	if result.Err != nil {
		return result
	}
	if item.Video && item.Located && c.Location != nil {
		changed, err := c.Location(ctx, files[0], item.Latitude, item.Longitude)
		switch {
		case err != nil:
			result.Note = "location could not be added"
		case changed:
			result.Note = "location added"
			// The file differs now; an earlier run may have uploaded it already.
			sum, err := fileSum(files[0])
			if err != nil {
				result.Err = err
				return result
			}
			if need, result.Err = c.missing(ctx, need, item, sum, &result); result.Err != nil {
				return result
			}
		}
	}
	// Google Photos dates a file without a date inside by the file's time.
	if item.Taken > 0 {
		taken := time.UnixMilli(item.Taken)
		for _, file := range files {
			if err := os.Chtimes(file, taken, taken); err != nil {
				result.Err = err
				return result
			}
		}
	}
	var problems []string
	for _, a := range need {
		split, err := c.upload(ctx, a, files)
		if split {
			result.Note = "Live Photo uploaded as a separate photo and video"
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", a.Name, err))
			continue
		}
		if err := a.Done.Add(item.ID); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		result.Copied = append(result.Copied, a.Name)
	}
	if problems != nil {
		result.Err = errors.New(strings.Join(problems, "; "))
	}
	return result
}

// upload sends the item; split reports a Live Photo that had to go as two files.
func (c *Copier) upload(ctx context.Context, a Account, files []string) (split bool, err error) {
	send := func(paths []string) error {
		notPair := false
		err := retry(ctx, func() error {
			err := a.Target.Upload(ctx, paths)
			if errors.Is(err, backend.ErrGunshotRemoteComponentExists) {
				return nil
			}
			if errors.Is(err, backend.ErrGunshotNotPair) {
				notPair = true // Trying again cannot help.
				return nil
			}
			return err
		})
		if notPair {
			return backend.ErrGunshotNotPair
		}
		return err
	}
	err = send(files)
	if len(files) == 2 && errors.Is(err, backend.ErrGunshotNotPair) {
		for _, file := range files {
			if err := send([]string{file}); err != nil {
				return true, err
			}
		}
		return true, nil
	}
	return false, err
}

func fileSum(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha1.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// save downloads link to path and returns its size and SHA-1.
func (c *Copier) save(ctx context.Context, link, path string, limit int64) (int64, []byte, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return 0, nil, err
	}
	h := sha1.New()
	n, err := c.Source.Download(ctx, link, io.MultiWriter(f, h), limit, func(int64, int64) {})
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return n, h.Sum(nil), err
}

// fileName makes a listed name safe to create, keeping its extension.
func fileName(name, id string) string {
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for len(stem) > 150 {
		runes := []rune(stem)
		stem = string(runes[:len(runes)-1])
	}
	if strings.Trim(stem, ". ") == "" {
		stem = "photo-" + hex.EncodeToString([]byte(id))[:12]
	}
	if len(ext) > 10 {
		ext = ""
	}
	return stem + ext
}

func extensionOf(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	head := make([]byte, 12)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	switch {
	case bytes.HasPrefix(head, []byte{0xff, 0xd8, 0xff}):
		return ".jpg"
	case bytes.HasPrefix(head, []byte("\x89PNG")):
		return ".png"
	case bytes.HasPrefix(head, []byte("GIF8")):
		return ".gif"
	case len(head) == 12 && string(head[4:8]) == "ftyp":
		switch brand := string(head[8:]); {
		case brand == "qt  ":
			return ".mov"
		case slices.Contains([]string{"heic", "heix", "mif1", "msf1", "hevc"}, brand):
			return ".heic"
		}
		return ".mp4"
	}
	return ""
}

// fetch downloads the item's original: one file, or a Live Photo's still and video.
func (c *Copier) fetch(ctx context.Context, item Item, dir string) ([]string, int64, error) {
	problem := errors.New("Google gave no download address")
	limit := int64(20) << 30
	if item.Size > 0 {
		limit = item.Size + item.Size/10 + 1<<20
	}
	for _, key := range item.MediaKeys {
		links, err := c.Source.DownloadLinks(ctx, key)
		if err != nil {
			problem = err
			continue
		}
		part := filepath.Join(dir, "download")
		var size int64
		found, tried := false, 0
		for _, link := range links {
			if strings.HasPrefix(link.Field, "1.5.5.") || tried == mainLinks {
				continue
			}
			tried++
			n, sum, err := c.save(ctx, link.URL, part, limit)
			if err != nil {
				problem = err
				continue
			}
			// Only the original is copied: its fingerprint, or without one its size.
			if (item.SHA1 != nil && bytes.Equal(sum, item.SHA1)) || (item.SHA1 == nil && n == item.Size) {
				size, found = n, true
				break
			}
			problem = errors.New("the download is not the original file")
		}
		if !found {
			continue
		}
		name := fileName(item.Name, item.ID)
		if filepath.Ext(name) == "" {
			name += extensionOf(part)
		}
		path := filepath.Join(dir, name)
		if err := os.Rename(part, path); err != nil {
			return nil, 0, err
		}
		// A still smaller than the listed item has its video in a second file.
		if item.Video || item.Size <= size {
			return []string{path}, size, nil
		}
		index := slices.IndexFunc(links, func(l backend.GunshotDownloadLink) bool { return l.Field == liveVideo })
		if index < 0 {
			if item.Motion {
				problem = errors.New("Google gave no address for the Live Photo's video")
				continue
			}
			return []string{path}, size, nil
		}
		video := filepath.Join(dir, "video")
		n, _, err := c.save(ctx, links[index].URL, video, limit)
		if err != nil {
			problem = err
			continue
		}
		// The video has no listed fingerprint; the two sizes must add up.
		if size+n != item.Size {
			problem = errors.New("the Live Photo's video is incomplete")
			continue
		}
		// The upload pairs a still only with a .mov.
		pair := strings.TrimSuffix(path, filepath.Ext(path)) + ".mov"
		if pair == path {
			problem = errors.New("the Live Photo's two files have the same name")
			continue
		}
		if err := os.Rename(video, pair); err != nil {
			return nil, 0, err
		}
		return []string{path, pair}, size + n, nil
	}
	return nil, 0, problem
}
