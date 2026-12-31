package service

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	backend "app/backend"

	"github.com/tqmane/gunshot/internal/remote"
)

// The test of copying from an account's library (remote_source_test): signs in to the
// account, lists its library and downloads a photo, a Live Photo and a video to see
// whether Google returns the original files. The sign-in is used for this request only
// and nothing about it is stored. Nothing in the account changes.

type librarySource interface {
	List(context.Context, func(backend.GunshotLibraryItem)) error
	DownloadLinks(context.Context, string) ([]backend.GunshotDownloadLink, string, error)
	Download(context.Context, string, io.Writer, int64, func(int64, int64)) (int64, error)
	FindByHash([]byte) (string, error)
}

// openLibrary reads a signed-in account's library; tests replace it.
var openLibrary = func(credential string) (librarySource, error) {
	return backend.GunshotOpenLibrary(credential)
}

const (
	sourcePhotoLimit = 100 << 20
	sourceVideoLimit = 300 << 20
	sourceLinkTries  = 4
	sourceShapeLimit = 3000
)

var sourceKinds = []string{"photo", "live", "video"}

// sourceCheck says what a downloaded file's hash agrees with.
type sourceCheck struct {
	// Hashes: the listing's hashes the file matches ("first", "second", "key").
	Hashes []string `json:"hashes,omitempty"`
	// Google: what Google answers for these exact bytes: "this item", "another item",
	// "not found" or "lookup failed".
	Google string `json:"google,omitempty"`
	Match  bool   `json:"match"`
}

type sourceAttempt struct {
	sourceCheck
	Field string `json:"field"`
	Bytes int64  `json:"bytes"`
	Type  string `json:"type,omitempty"`
	Brand string `json:"brand,omitempty"`
	Error string `json:"error,omitempty"`
}

type sourceEntry struct {
	sourceCheck
	Ext   string `json:"ext"`
	Bytes int64  `json:"bytes"`
}

type sourceSample struct {
	Kind     string `json:"kind"`
	Ext      string `json:"ext"`
	Size     int64  `json:"size"`
	Taken    int64  `json:"taken"`
	Origin   int    `json:"origin"`
	Location bool   `json:"location"`
	Original bool   `json:"original"`
	Hash     bool   `json:"hash"`
	// Agree: which of the listing's hashes are equal to each other.
	Agree    string          `json:"agree"`
	Place    string          `json:"place,omitempty"`
	Matched  bool            `json:"matched"`
	File     string          `json:"file,omitempty"`
	Attempts []sourceAttempt `json:"attempts"`
	Entries  []sourceEntry   `json:"entries,omitempty"`
	Shape    string          `json:"shape"`
	Reply    string          `json:"reply,omitempty"`
	Error    string          `json:"error,omitempty"`
}

type sourceReport struct {
	Email        string          `json:"email"`
	Error        string          `json:"error,omitempty"`
	Listed       int             `json:"listed"`
	Photos       int             `json:"photos"`
	Videos       int             `json:"videos"`
	Live         int             `json:"live"`
	Bytes        int64           `json:"bytes"`
	Trashed      int             `json:"trashed"`
	Location     int             `json:"location"`
	Original     int             `json:"original"`
	Charged      int             `json:"charged"`
	Partner      int             `json:"partner"`
	Shared       int             `json:"shared"`
	NoHash       int             `json:"noHash"`
	NonCanonical int             `json:"nonCanonical"`
	Oldest       int64           `json:"oldest"`
	Newest       int64           `json:"newest"`
	Samples      []*sourceSample `json:"samples"`
}

func short(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// better reports whether item makes a more telling sample than current: one with a
// location first, then the older one.
func better(item, current *backend.GunshotLibraryItem) bool {
	if current == nil {
		return true
	}
	if item.Location != current.Location {
		return item.Location
	}
	return item.Taken < current.Taken
}

func (r *sourceReport) add(item backend.GunshotLibraryItem, picks map[string]*backend.GunshotLibraryItem, limit int64) {
	r.Listed++
	if item.Trashed {
		r.Trashed++
		return
	}
	kind, most := "photo", int64(sourcePhotoLimit)
	switch {
	case item.Video:
		kind, most = "video", sourceVideoLimit
		r.Videos++
	case item.Motion:
		kind = "live"
		r.Live++
	default:
		r.Photos++
	}
	r.Bytes += item.Size
	for flag, count := range map[*int]bool{
		&r.Location: item.Location, &r.Original: item.Original, &r.Charged: item.QuotaBytes > 0,
		&r.Partner: item.Origin == 3, &r.Shared: item.Origin == 4, &r.NoHash: item.SHA1 == nil, &r.NonCanonical: item.NonCanonical,
	} {
		if count {
			*flag++
		}
	}
	if item.Taken > 0 {
		if r.Oldest == 0 || item.Taken < r.Oldest {
			r.Oldest = item.Taken
		}
		r.Newest = max(r.Newest, item.Taken)
	}
	if limit > 0 {
		most = min(most, limit)
	}
	if item.SHA1 != nil && item.Size > 0 && item.Size <= most && better(&item, picks[kind]) {
		picks[kind] = &item
	}
}

// fileType names a file by its first bytes.
func fileType(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte{0xff, 0xd8, 0xff}):
		return "jpg"
	case bytes.HasPrefix(head, []byte("\x89PNG")):
		return "png"
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		return "zip"
	case bytes.HasPrefix(head, []byte("GIF8")):
		return "gif"
	case bytes.HasPrefix(head, []byte("II*\x00")), bytes.HasPrefix(head, []byte("MM\x00*")):
		return "dng"
	case len(head) >= 12 && string(head[4:8]) == "ftyp":
		switch brand := string(head[8:12]); {
		case brand == "qt  ":
			return "mov"
		case slices.Contains([]string{"heic", "heix", "mif1", "msf1", "hevc"}, brand):
			return "heic"
		}
		return "mp4"
	case bytes.HasPrefix(head, []byte("<")):
		return "html"
	}
	return "unknown"
}

// checkSum compares a hash with the listing's and asks Google about it.
func checkSum(library librarySource, item *backend.GunshotLibraryItem, sum []byte) sourceCheck {
	var c sourceCheck
	for _, name := range []string{"first", "second", "key"} {
		if bytes.Equal(item.Hashes[name], sum) {
			c.Hashes = append(c.Hashes, name)
		}
	}
	switch key, err := library.FindByHash(sum); {
	case err != nil:
		c.Google = "lookup failed"
	case key == "":
		c.Google = "not found"
	case key == item.MediaKey:
		c.Google = "this item"
	default:
		c.Google = "another item"
	}
	c.Match = len(c.Hashes) > 0 || c.Google == "this item" || c.Google == "another item"
	return c
}

// agreement lists the pairs of the listing's hashes and whether they are equal.
func agreement(hashes map[string][]byte) string {
	var parts []string
	for _, pair := range [][2]string{{"first", "key"}, {"second", "key"}, {"first", "second"}} {
		a, b := hashes[pair[0]], hashes[pair[1]]
		switch {
		case a == nil || b == nil:
			parts = append(parts, pair[0]+"/"+pair[1]+" missing")
		case bytes.Equal(a, b):
			parts = append(parts, pair[0]+"="+pair[1])
		default:
			parts = append(parts, pair[0]+"≠"+pair[1])
		}
	}
	return strings.Join(parts, ", ")
}

// zipEntries describes what a zipped download holds.
func zipEntries(library librarySource, item *backend.GunshotLibraryItem, file string) []sourceEntry {
	z, err := zip.OpenReader(file)
	if err != nil {
		return nil
	}
	defer z.Close()
	var entries []sourceEntry
	for _, f := range z.File {
		if len(entries) == 8 {
			break
		}
		entry := sourceEntry{Ext: strings.ToLower(path.Ext(f.Name)), Bytes: int64(f.UncompressedSize64)}
		if r, err := f.Open(); err == nil {
			h := sha1.New()
			if _, err := io.Copy(h, io.LimitReader(r, sourceVideoLimit)); err == nil {
				entry.sourceCheck = checkSum(library, item, h.Sum(nil))
			}
			r.Close()
		}
		entries = append(entries, entry)
	}
	return entries
}

// unzipType is the extension an extracted entry is saved with; only known media types.
func unzipType(ext string) string {
	if t := strings.TrimPrefix(ext, "."); slices.Contains([]string{"heic", "jpg", "jpeg", "png", "dng", "mov", "mp4"}, t) {
		return t
	}
	return "bin"
}

func unzip(file string, index int, to string) error {
	z, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer z.Close()
	if index >= len(z.File) {
		return errRequest
	}
	r, err := z.File[index].Open()
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, io.LimitReader(r, sourceVideoLimit))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

type headWriter struct{ head []byte }

func (h *headWriter) Write(b []byte) (int, error) {
	if n := 16 - len(h.head); n > 0 {
		h.head = append(h.head, b[:min(n, len(b))]...)
	}
	return len(b), nil
}

// trySample downloads the item from the addresses Google gives until one is the original.
func trySample(ctx context.Context, library librarySource, item *backend.GunshotLibraryItem, s *sourceSample, dest string, limit int64, progress func(int64, int64)) {
	links, reply, err := library.DownloadLinks(ctx, item.MediaKey)
	s.Reply = short(reply, sourceShapeLimit)
	if err != nil {
		s.Error = short(err.Error(), 300)
		return
	}
	if len(links) == 0 {
		s.Error = "no download address in the reply"
		return
	}
	most := max(item.Size*3, 20<<20)
	if limit > 0 {
		most = min(most, limit)
	}
	part, kept := filepath.Join(dest, s.Kind+".part"), ""
	defer os.Remove(part)
	for _, link := range links[:min(len(links), sourceLinkTries)] {
		if ctx.Err() != nil {
			return
		}
		attempt := sourceAttempt{Field: link.Field}
		f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
		if err != nil {
			s.Error = short(err.Error(), 300)
			return
		}
		h, head := sha1.New(), &headWriter{}
		attempt.Bytes, err = library.Download(ctx, link.URL, io.MultiWriter(f, h, head), most, progress)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			attempt.Error = short(err.Error(), 200)
			s.Attempts = append(s.Attempts, attempt)
			continue
		}
		attempt.Type = fileType(head.head)
		if len(head.head) >= 12 && string(head.head[4:8]) == "ftyp" {
			attempt.Brand = string(head.head[8:12])
		}
		attempt.sourceCheck = checkSum(library, item, h.Sum(nil))
		if attempt.Type == "zip" {
			s.Entries = zipEntries(library, item, part)
			attempt.Match = attempt.Match || slices.ContainsFunc(s.Entries, func(e sourceEntry) bool { return e.Match })
		}
		s.Attempts = append(s.Attempts, attempt)
		// Keep the original; until one is found, the first file that is media.
		if (attempt.Match && !s.Matched) || (kept == "" && attempt.Type != "html" && attempt.Type != "unknown") {
			name := s.Kind + "." + attempt.Type
			if kept != "" {
				_ = os.Remove(filepath.Join(dest, kept))
			}
			if os.Rename(part, filepath.Join(dest, name)) == nil {
				kept = name
			}
		}
		if attempt.Match {
			s.Matched = true
			// A Live Photo has a still and a video: look at every address.
			if s.Kind != "live" {
				break
			}
		}
	}
	s.File = kept
	if strings.HasSuffix(kept, ".zip") {
		zipped := filepath.Join(dest, kept)
		// The original inside (else the still) is what gets checked for location and date.
		index := slices.IndexFunc(s.Entries, func(e sourceEntry) bool { return e.Match })
		if index < 0 {
			index = slices.IndexFunc(s.Entries, func(e sourceEntry) bool { return e.Ext == ".heic" || e.Ext == ".jpg" })
		}
		if index >= 0 {
			name := s.Kind + "." + unzipType(s.Entries[index].Ext)
			if unzip(zipped, index, filepath.Join(dest, name)) == nil {
				s.File = name
				_ = os.Remove(zipped)
			}
		}
	}
}

func (e *Engine) sourceTest(r Request) (any, error) {
	if !validTransferID(r.ID) || len(r.Secret) == 0 || len(r.Secret) > 8192 || r.Max < 0 {
		return nil, errRequest
	}
	if err := remote.CheckDest(r.Dest, e.root); err != nil {
		return nil, errRequest
	}
	ctx, t, end, err := e.startTransfer(r.ID)
	if err != nil {
		return nil, err
	}
	defer end()
	email, credential, err := copyExchange(r.Secret)
	if err != nil {
		return nil, errors.New("sign-in failed")
	}
	library, err := openLibrary(credential)
	if err != nil {
		return nil, err
	}
	report := &sourceReport{Email: email, Samples: []*sourceSample{}}
	picks := map[string]*backend.GunshotLibraryItem{}
	err = library.List(ctx, func(item backend.GunshotLibraryItem) {
		report.add(item, picks, r.Max)
		t.done.Store(int64(report.Listed))
	})
	if ctx.Err() != nil {
		return nil, context.Canceled
	}
	if err != nil {
		// What was read so far is still worth reporting.
		report.Error = short(err.Error(), 2000)
	}
	for _, kind := range sourceKinds {
		item := picks[kind]
		if item == nil {
			continue
		}
		sample := &sourceSample{Kind: kind, Ext: short(strings.ToLower(filepath.Ext(item.Name)), 8), Size: item.Size,
			Taken: item.Taken, Origin: item.Origin, Location: item.Location, Original: item.Original, Hash: item.SHA1 != nil,
			Agree: agreement(item.Hashes), Place: item.Place,
			Shape: short(item.Shape, sourceShapeLimit), Attempts: []sourceAttempt{}}
		report.Samples = append(report.Samples, sample)
		t.done.Store(0)
		t.total.Store(item.Size)
		trySample(ctx, library, item, sample, r.Dest, r.Max, func(done, total int64) {
			t.done.Store(done)
			t.total.Store(max(total, item.Size))
		})
		if ctx.Err() != nil {
			return nil, context.Canceled
		}
	}
	return report, nil
}
