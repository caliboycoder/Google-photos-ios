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
	// FindByHash returns the media key of the source's item with exactly these bytes.
	FindByHash([]byte) (string, error)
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
	// Where the download reply holds the original of a photo and of a video.
	photoOriginal = "1.5.2.6"
	videoOriginal = "1.5.3.5"
	liveVideo     = "1.5.5.2.5" // Where the download reply holds a Live Photo's video.
	spareSpace    = 2 << 30
)

// Result is what happened to one item.
type Result struct {
	Item Item
	// Copied and Had list the accounts it was uploaded to and those that already had it.
	Copied, Had []string
	Bytes       int64 // Downloaded.
	Note        string
	// Unconfirmed: copied with exactly the listed size, but neither the listed
	// fingerprint nor Google's lookup confirms the content.
	Unconfirmed bool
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
	// Limit, when set, is told that Google limits downloads of a kind ("video", "Live
	// Photo" or "photo") until a time; the zero time says the limit lifted.
	Limit func(kind string, until time.Time)
	// FailedBefore reports an item that failed in an earlier run. When the source again
	// does not deliver it, that is no sign of a general problem and does not count
	// towards FailureLimit: such items come last and together, and would otherwise end
	// every run before the rest of them.
	FailedBefore func(id string) bool

	mu     sync.Mutex
	paused map[string]time.Time
	steps  map[string]int
}

// Variables so that tests do not wait.
var (
	LimitWait    = 5 * time.Minute // Doubled each time, up to LimitWaitMax.
	LimitWaitMax = time.Hour
	// limitTries is how many waits in a row may end in another refusal, once nothing
	// else is left to copy, before the run ends.
	limitTries = 6
)

// LimitedError: Google still limited downloads, so some items were not tried.
type LimitedError struct{ Left int }

func (e *LimitedError) Error() string {
	return fmt.Sprintf("%d items were not copied because Google is limiting their download; run again later", e.Left)
}

func kindOf(item Item) string {
	switch {
	case item.Video:
		return "video"
	case item.Motion:
		return "Live Photo"
	}
	return "photo"
}

func (c *Copier) pausedUntil(kind string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.paused[kind]
}

// pause holds back a kind of item after Google refused one.
func (c *Copier) pause(kind string, retryAfter time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.paused == nil {
		c.paused, c.steps = map[string]time.Time{}, map[string]int{}
	}
	if time.Now().Before(c.paused[kind]) {
		return // Another item was refused just before.
	}
	wait := LimitWait << min(c.steps[kind], 10)
	wait = max(min(wait, LimitWaitMax), retryAfter)
	c.steps[kind]++
	c.paused[kind] = time.Now().Add(wait)
	if c.Limit != nil {
		c.Limit(kind, c.paused[kind])
	}
}

// lifted notes that a download of this kind worked again.
func (c *Copier) lifted(kind string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.steps[kind] == 0 {
		return
	}
	c.steps[kind] = 0
	delete(c.paused, kind)
	if c.Limit != nil {
		c.Limit(kind, time.Time{})
	}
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
// Items Google refuses to send for now are set aside while the others go on, and tried
// again later; that is not a failure.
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
	var mu sync.Mutex // Guards failures, aside and calls to Report.
	failures := 0
	var aside []Item
	// attempt copies one item; false when Google refused it for now.
	attempt := func(item Item) bool {
		result := c.gated(ctx, item)
		if ctx.Err() != nil && result.Err != nil {
			return true // Stopping: not a failure of this item.
		}
		var limited *backend.GunshotRateLimitError
		if errors.As(result.Err, &limited) {
			c.pause(kindOf(item), limited.RetryAfter)
			return false
		}
		if result.Err == nil && result.Bytes > 0 {
			c.lifted(kindOf(item))
		}
		var fetching *fetchError
		known := c.FailedBefore != nil && errors.As(result.Err, &fetching) && c.FailedBefore(item.ID)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case result.Err == nil:
			failures = 0
		case !known:
			failures++
		}
		c.Report(result)
		if failures >= FailureLimit {
			cancel(errStopped)
		}
		return true
	}
	queue := make(chan Item)
	var wg sync.WaitGroup
	for range max(c.Parallel, 1) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range queue {
				if time.Now().Before(c.pausedUntil(kindOf(item))) || !attempt(item) {
					mu.Lock()
					aside = append(aside, item)
					mu.Unlock()
				}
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
	// What was set aside, one at a time, the kind that may be tried soonest first.
	for refused := 0; len(aside) > 0 && ctx.Err() == nil; {
		next := 0
		for i, item := range aside {
			if c.pausedUntil(kindOf(item)).Before(c.pausedUntil(kindOf(aside[next]))) {
				next = i
			}
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(time.Until(c.pausedUntil(kindOf(aside[next])))):
		}
		if attempt(aside[next]) {
			aside = slices.Delete(aside, next, next+1)
			refused = 0
		} else if refused++; refused >= limitTries {
			return &LimitedError{len(aside)}
		}
	}
	return context.Cause(ctx)
}

// fetchError: the source did not deliver the item.
type fetchError struct{ err error }

func (e *fetchError) Error() string { return e.err.Error() }
func (e *fetchError) Unwrap() error { return e.err }

// retry runs f until it succeeds, a few times.
func retry(ctx context.Context, f func() error) error {
	for attempt := 1; ; attempt++ {
		err := f()
		var limited *backend.GunshotRateLimitError
		if err == nil || attempt >= maxAttempts || ctx.Err() != nil || errors.As(err, &limited) {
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
		files, result.Bytes, result.Unconfirmed, err = c.fetch(ctx, item, dir)
		return err
	})
	if result.Err != nil {
		result.Err = &fetchError{result.Err}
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
		switch {
		case split:
			result.Note = "Live Photo uploaded as a separate photo and video"
		case err == nil && len(files) == 2 && !backend.GunshotIsLivePair(files):
			result.Note = "linked as a Live Photo although its two files are tagged differently"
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

// original reports whether a download is a stored file of the source, unchanged: its
// fingerprint is the listed one, or Google says it holds exactly these bytes (for some
// items the listed fingerprint is of something else). Without a listed fingerprint the
// size must agree.
func (c *Copier) original(item Item, sum []byte, size int64) bool {
	if item.SHA1 != nil && bytes.Equal(sum, item.SHA1) {
		return true
	}
	if item.SHA1 == nil && size == item.Size {
		return true
	}
	key, err := c.Source.FindByHash(sum)
	return err == nil && key != ""
}

// fetch downloads the item's original: one file, or a Live Photo's still and video.
//
// For some items Google's listed fingerprint is of nothing it serves. The file at the
// original's address is then accepted only if it has exactly the listed size (a Live
// Photo: still and video together), and reported as unconfirmed.
func (c *Copier) fetch(ctx context.Context, item Item, dir string) (files []string, bytesRead int64, unconfirmed bool, err error) {
	problem := errors.New("Google gave no download address")
	limit := int64(20) << 30
	// The listed size can be that of a smaller stored version than the download; the
	// file is checked afterwards, this only stops a runaway one.
	if item.Size > 0 {
		limit = max(item.Size*4, item.Size+500<<20)
	}
	for _, key := range item.MediaKeys {
		links, err := c.Source.DownloadLinks(ctx, key)
		var limited *backend.GunshotRateLimitError
		if errors.As(err, &limited) {
			return nil, 0, false, err // Asking again only adds to it.
		}
		if err != nil {
			problem = err
			continue
		}
		part, candidate := filepath.Join(dir, "download"), filepath.Join(dir, "candidate")
		_ = os.Remove(candidate)
		var size, candidateSize int64
		found, tried := false, 0
		for _, link := range links {
			if strings.HasPrefix(link.Field, "1.5.5.") || tried == mainLinks {
				continue
			}
			tried++
			n, sum, err := c.save(ctx, link.URL, part, limit)
			if errors.As(err, &limited) {
				return nil, 0, false, err
			}
			if err != nil {
				problem = err
				continue
			}
			if c.original(item, sum, n) {
				size, found = n, true
				break
			}
			problem = fmt.Errorf("the download is not the original file (got %d bytes, listed %d)", n, item.Size)
			// Kept in case nothing can be confirmed: the original's own address, with a
			// size that can be the listed item or, for a Live Photo, part of it.
			if (link.Field == photoOriginal || (item.Video && link.Field == videoOriginal)) &&
				(n == item.Size || (item.Motion && n < item.Size)) {
				if err := os.Rename(part, candidate); err != nil {
					return nil, 0, false, err
				}
				candidateSize = n
			}
		}
		exact := false // Only the size vouches for it: every part must then add up.
		if !found {
			if candidateSize == 0 {
				continue
			}
			if err := os.Rename(candidate, part); err != nil {
				return nil, 0, false, err
			}
			size, exact = candidateSize, true
		}
		name := fileName(item.Name, item.ID)
		if filepath.Ext(name) == "" {
			name += extensionOf(part)
		}
		path := filepath.Join(dir, name)
		if err := os.Rename(part, path); err != nil {
			return nil, 0, false, err
		}
		// A still smaller than the listed item has its video in a second file; one of
		// exactly that size holds it inside. A Live Photo is never copied without it.
		if item.Video || size == item.Size || (!item.Motion && size > item.Size) {
			return []string{path}, size, exact, nil
		}
		index := slices.IndexFunc(links, func(l backend.GunshotDownloadLink) bool { return l.Field == liveVideo })
		if index < 0 {
			if item.Motion {
				problem = errors.New("Google gave no address for the Live Photo's video")
				continue
			}
			return []string{path}, size, exact, nil
		}
		video := filepath.Join(dir, "video")
		n, _, err := c.save(ctx, links[index].URL, video, limit)
		if errors.As(err, &limited) {
			return nil, 0, false, err
		}
		if err != nil {
			problem = err
			continue
		}
		// The video has no listed fingerprint; the two sizes must add up.
		if size+n != item.Size {
			problem = fmt.Errorf("the Live Photo's video is incomplete (photo %d + video %d bytes, listed %d)", size, n, item.Size)
			continue
		}
		// The upload pairs a still only with a .mov.
		pair := strings.TrimSuffix(path, filepath.Ext(path)) + ".mov"
		if pair == path {
			problem = errors.New("the Live Photo's two files have the same name")
			continue
		}
		if err := os.Rename(video, pair); err != nil {
			return nil, 0, false, err
		}
		return []string{path, pair}, size + n, exact, nil
	}
	return nil, 0, false, problem
}
