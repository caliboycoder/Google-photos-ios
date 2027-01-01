package librarycopy

import (
	"bytes"
	"context"
	"crypto/sha1"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	backend "app/backend"
)

type fakeSource struct {
	entries []backend.GunshotLibraryItem
	links   map[string][]backend.GunshotDownloadLink
	files   map[string]string
	mu      sync.Mutex
	got     []string       // Links downloaded.
	stored  []string       // Contents Google recognises.
	limited map[string]int // Link: how many more times it is refused.
}

func (f *fakeSource) List(_ context.Context, each func(backend.GunshotLibraryItem)) error {
	for _, e := range f.entries {
		each(e)
	}
	return nil
}

func (f *fakeSource) DownloadLinks(_ context.Context, key string) ([]backend.GunshotDownloadLink, error) {
	return f.links[key], nil
}

// FindByHash knows the files listed in stored.
func (f *fakeSource) FindByHash(sum []byte) (string, error) {
	for _, content := range f.stored {
		if bytes.Equal(digest(content), sum) {
			return "key", nil
		}
	}
	return "", nil
}

func (f *fakeSource) Download(_ context.Context, link string, w io.Writer, limit int64, _ func(int64, int64)) (int64, error) {
	f.mu.Lock()
	f.got = append(f.got, link)
	refuse := f.limited[link] > 0
	if refuse {
		f.limited[link]--
	}
	f.mu.Unlock()
	if refuse {
		return 0, &backend.GunshotRateLimitError{Host: "video"}
	}
	content, ok := f.files[link]
	if !ok || int64(len(content)) > limit {
		return 0, errors.New("download failed")
	}
	n, err := io.WriteString(w, content)
	return int64(n), err
}

type fakeTarget struct {
	mu      sync.Mutex
	has     map[string]bool // Hex of SHA-1.
	uploads []string        // "name=content+name=content@unix time"
	fail    func([]string) error
}

func (f *fakeTarget) Has(_ context.Context, sum []byte) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.has[string(sum)], nil
}

func (f *fakeTarget) Upload(_ context.Context, paths []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		if err := f.fail(paths); err != nil {
			return err
		}
	}
	var parts []string
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, _ := os.Stat(path)
		parts = append(parts, filepath.Base(path)+"="+string(b)+"@"+info.ModTime().UTC().Format("2006"))
		sum := sha1.Sum(b)
		if f.has == nil {
			f.has = map[string]bool{}
		}
		f.has[string(sum[:])] = true
	}
	f.uploads = append(f.uploads, strings.Join(parts, "+"))
	return nil
}

func digest(s string) []byte {
	h := sha1.Sum([]byte(s))
	return h[:]
}

const (
	jpg = "\xff\xd8\xff photo"
	mov = "\x00\x00\x00\x14ftypqt   live video"
	mp4 = "\x00\x00\x00\x14ftypmp42 movie"
)

var taken2015 = time.Date(2015, 6, 1, 0, 0, 0, 0, time.UTC).UnixMilli()

func entry(key, name, content string, change func(*backend.GunshotLibraryItem)) backend.GunshotLibraryItem {
	e := backend.GunshotLibraryItem{MediaKey: key, Name: name, Size: int64(len(content)), Taken: taken2015,
		Hashes: map[string][]byte{"second": digest(content), "first": digest("other")}}
	if change != nil {
		change(&e)
	}
	return e
}

func link(field, url string) backend.GunshotDownloadLink {
	return backend.GunshotDownloadLink{Field: field, URL: url}
}

func library() *fakeSource {
	return &fakeSource{
		entries: []backend.GunshotLibraryItem{
			entry("p1", "IMG_1.jpg", jpg, nil),
			entry("p1-again", "IMG_1.jpg", jpg, nil), // Listed twice.
			entry("bin", "gone.jpg", "x", func(e *backend.GunshotLibraryItem) { e.Trashed = true }),
			entry("live", "IMG_2.jpg", jpg+"2", func(e *backend.GunshotLibraryItem) {
				e.Motion, e.Size, e.Taken = true, int64(len(jpg+"2")+len(mov)), taken2015+1
			}),
			entry("vid", "IMG_3.MOV", mp4, func(e *backend.GunshotLibraryItem) {
				e.Video, e.Location, e.Latitude, e.Longitude, e.Taken = true, true, 12.9, -77.5, taken2015+2
			}),
		},
		links: map[string][]backend.GunshotDownloadLink{
			"p1":       {link("1.5.2.6", "gone"), link("1.5.2.5", "edited")},
			"p1-again": {link("1.5.2.6", "p1")},
			"live":     {link("1.5.2.6", "still"), link("1.5.5.2.5", "motion"), link("1.5.5.3", "zip")},
			"vid":      {link("1.5.3.5", "vid")},
		},
		files: map[string]string{"edited": jpg + "!", "p1": jpg, "still": jpg + "2", "motion": mov, "vid": mp4},
	}
}

func copier(t *testing.T, source Source, targets ...*fakeTarget) *Copier {
	t.Helper()
	RetryDelay = time.Millisecond
	dir := t.TempDir()
	c := &Copier{Source: source, Work: filepath.Join(dir, "work"), Parallel: 2, Report: func(Result) {}}
	for i, target := range targets {
		name := string(rune('a'+i)) + "@example.com"
		ledger, err := OpenLedger(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		c.Accounts = append(c.Accounts, Account{name, target, ledger})
	}
	return c
}

func TestScanCountsUniqueFiles(t *testing.T) {
	l, err := Scan(context.Background(), library(), "s@example.com", func(int) {})
	if err != nil {
		t.Fatal(err)
	}
	photos, videos, live, archived, size := l.Totals()
	if l.Listed != 5 || l.Trashed != 1 || len(l.Items) != 3 || photos != 1 || videos != 1 || live != 1 || archived != 0 ||
		size != int64(len(jpg)+len(jpg+"2")+len(mov)+len(mp4)) {
		t.Fatalf("%+v: %d %d %d %d %d", l, photos, videos, live, archived, size)
	}
	if first := l.Items[0]; !slices.Equal(first.MediaKeys, []string{"p1", "p1-again"}) || l.Items[2].Latitude != 12.9 {
		t.Fatalf("items %+v", l.Items)
	}
	path := filepath.Join(t.TempDir(), "library.json")
	if err := l.Save(path); err != nil {
		t.Fatal(err)
	}
	again, err := LoadLibrary(path)
	if err != nil || len(again.Items) != 3 || !bytes.Equal(again.Items[0].SHA1, digest(jpg)) || again.Items[2].Longitude != -77.5 {
		t.Fatalf("%v %+v", err, again)
	}
}

func TestCopyOriginalsOnce(t *testing.T) {
	source := library()
	l, _ := Scan(context.Background(), source, "s", func(int) {})
	has := &fakeTarget{has: map[string]bool{string(digest(jpg)): true}}
	empty := &fakeTarget{}
	c := copier(t, source, has, empty)
	located := 0
	c.Location = func(_ context.Context, path string, lat, lon float64) (bool, error) {
		located++
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return false, err
		}
		defer f.Close()
		_, err = f.WriteString(" at home")
		return lat == 12.9 && lon == -77.5, err
	}
	var failed []error
	c.Report = func(r Result) {
		if r.Err != nil {
			failed = append(failed, r.Err)
		}
	}
	if err := c.Run(context.Background(), l.Items); err != nil || failed != nil {
		t.Fatal(err, failed)
	}
	want := []string{
		"IMG_1.jpg=" + jpg + "@2015",
		"IMG_2.jpg=" + jpg + "2@2015+IMG_2.mov=" + mov + "@2015",
		"IMG_3.MOV=" + mp4 + " at home@2015",
	}
	slices.Sort(empty.uploads)
	if !slices.Equal(empty.uploads, want) {
		t.Fatalf("uploads %q", empty.uploads)
	}
	// The account that had the photo gets only the others.
	slices.Sort(has.uploads)
	if !slices.Equal(has.uploads, want[1:]) || located != 1 {
		t.Fatalf("second account %q, %d", has.uploads, located)
	}
	// A second run does nothing; only the originals were taken.
	source.got = nil
	if left := c.Pending(l.Items); len(left) != 0 {
		t.Fatalf("pending %+v", left)
	}
	// Without the ledger, what the account already has is not uploaded again, also the
	// video whose copy differs from the original.
	fresh := copier(t, source, empty)
	fresh.Location = c.Location
	if err := fresh.Run(context.Background(), l.Items); err != nil {
		t.Fatal(err)
	}
	if len(empty.uploads) != 4 { // Only the Live Photo, which the account settles itself.
		t.Fatalf("again %q", empty.uploads)
	}
}

func TestCopyRefusesAlteredDownloadsAndStops(t *testing.T) {
	source := library()
	source.files["p1"] = jpg + " recompressed"
	source.files["motion"] = mov[:10]
	l, _ := Scan(context.Background(), source, "s", func(int) {})
	target := &fakeTarget{}
	c := copier(t, source, target)
	c.Parallel = 1
	errs := map[string]string{}
	c.Report = func(r Result) {
		if r.Err != nil {
			errs[r.Item.Name] = r.Err.Error()
		}
	}
	if err := c.Run(context.Background(), l.Items); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errs["IMG_1.jpg"], "not the original") || !strings.Contains(errs["IMG_2.jpg"], "incomplete") || len(errs) != 2 || len(target.uploads) != 1 {
		t.Fatalf("%v %q", errs, target.uploads)
	}
	if len(c.Pending(l.Items)) != 2 {
		t.Fatal("failed items stay pending")
	}
	if entries, _ := os.ReadDir(c.Work); len(entries) != 0 {
		t.Fatal("files left behind")
	}
	// Many failures in a row stop the run.
	many := make([]Item, 30)
	for i := range many {
		many[i] = Item{ID: strings.Repeat("a", i+1), Name: "x.jpg", MediaKeys: []string{"none"}, Size: 1}
	}
	reported := 0
	c.Report = func(Result) { reported++ }
	if err := c.Run(context.Background(), many); !errors.Is(err, errStopped) || reported >= 30 || reported < FailureLimit {
		t.Fatalf("%v after %d", err, reported)
	}
}

func TestUploadFallbacks(t *testing.T) {
	source := library()
	l, _ := Scan(context.Background(), source, "s", func(int) {})
	tries, pairs := 0, 0
	target := &fakeTarget{fail: func(paths []string) error {
		if len(paths) == 2 {
			pairs++
			return backend.ErrGunshotNotPair // Sent separately, without retrying the pair.
		}
		if strings.HasSuffix(paths[0], "IMG_1.jpg") {
			return backend.ErrGunshotRemoteComponentExists // Already there.
		}
		if strings.HasSuffix(paths[0], "IMG_3.MOV") {
			if tries++; tries < 3 {
				return errors.New("503")
			}
		}
		return nil
	}}
	c := copier(t, source, target)
	c.Parallel = 1
	split := 0
	c.Report = func(r Result) {
		if strings.Contains(r.Note, "separate") {
			split++
		}
	}
	if err := c.Run(context.Background(), l.Items); err != nil {
		t.Fatal(err)
	}
	if pairs != 1 || split != 1 {
		t.Fatalf("pair tried %d times, %d noted", pairs, split)
	}
	if len(c.Pending(l.Items)) != 0 || len(target.uploads) != 3 || tries != 3 {
		t.Fatalf("pending %v, uploads %q, tries %d", c.Pending(l.Items), target.uploads, tries)
	}
}

func TestFileNames(t *testing.T) {
	long := strings.Repeat("é", 200) + ".JPG"
	for name, want := range map[string]string{"IMG.JPG": "IMG.JPG", "a/b\\c\n.mov": "a_b_c_.mov", "..": "photo-", "": "photo-", long: "é"} {
		got := fileName(name, "abcdef123456")
		if !strings.HasPrefix(got, want) || len(got) > 165 || strings.ContainsAny(got, "/\\\n") {
			t.Fatalf("%q -> %q", name, got)
		}
	}
}

// The real exiftool, where it is installed: adds a location once and keeps the video data.
func TestAddLocationWithExifTool(t *testing.T) {
	if _, err := exec.LookPath("exiftool"); err != nil {
		t.Skip("exiftool not installed")
	}
	atom := func(name string, body []byte) []byte {
		n := len(body) + 8
		return append([]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n), name[0], name[1], name[2], name[3]}, body...)
	}
	mvhd := make([]byte, 100)
	mvhd[15] = 1 // Time scale.
	file := append(atom("ftyp", []byte("mp42\x00\x00\x00\x00mp42")), atom("moov", atom("mvhd", mvhd))...)
	file = append(file, atom("mdat", []byte("video data"))...)
	path := filepath.Join(t.TempDir(), "v.mp4")
	if err := os.WriteFile(path, file, 0600); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, false} {
		changed, err := AddLocation(context.Background(), path, 12.9, -77.5)
		if err != nil || changed != want {
			t.Fatalf("try %d: %v %v", i, changed, err)
		}
	}
	b, _ := os.ReadFile(path)
	if !bytes.Contains(b, []byte("video data")) || !bytes.Contains(b, []byte("+12.9")) {
		t.Fatal("location or video data missing")
	}
	if _, err := AddLocation(context.Background(), path, 91, 0); err == nil {
		t.Fatal("bad coordinates accepted")
	}
}

func TestFailedItemsGoLast(t *testing.T) {
	failed, _ := OpenLedger(filepath.Join(t.TempDir(), "failed"))
	failed.Add("a")
	failed.Add("c")
	items := []Item{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}
	FailedLast(items, failed)
	var got string
	for _, item := range items {
		got += item.ID
	}
	if got != "bdac" {
		t.Fatal(got)
	}
}

// An item cut off by the upload conditions is tried again and is not a failure.
func TestInterruptedItemsAreTriedAgain(t *testing.T) {
	source := library()
	l, _ := Scan(context.Background(), source, "s", func(int) {})
	cut := true
	target := &fakeTarget{fail: func([]string) error {
		if cut {
			return errors.New("connection lost")
		}
		return nil
	}}
	c := copier(t, source, target)
	c.Parallel = 1
	gates := 0
	c.Gate = func(ctx context.Context) (context.Context, func() bool, func()) {
		gates++
		wasCut := cut
		return ctx, func() bool { cut = false; return wasCut }, func() {}
	}
	failed := 0
	c.Report = func(r Result) {
		if r.Err != nil {
			failed++
		}
	}
	if err := c.Run(context.Background(), l.Items[:1]); err != nil || failed != 0 || gates != 2 || len(target.uploads) != 1 {
		t.Fatalf("%v failed %d gates %d uploads %q", err, failed, gates, target.uploads)
	}
}

// A listed fingerprint that is not the file's is settled by asking Google, and a
// download larger than listed is still checked rather than cut off.
func TestDownloadsGoogleRecognisesAreCopied(t *testing.T) {
	source := library()
	source.files["p1"] = jpg + " the stored file, larger than listed"
	l, _ := Scan(context.Background(), source, "s", func(int) {})
	target := &fakeTarget{}
	c := copier(t, source, target)
	var errs []string
	c.Report = func(r Result) {
		if r.Err != nil {
			errs = append(errs, r.Err.Error())
		}
	}
	if err := c.Run(context.Background(), l.Items[:1]); err != nil || len(errs) != 1 || !strings.Contains(errs[0], "bytes, listed") {
		t.Fatalf("%v %v", err, errs)
	}
	source.stored, errs = []string{source.files["p1"]}, nil
	if err := c.Run(context.Background(), l.Items[:1]); err != nil || errs != nil || len(target.uploads) != 1 {
		t.Fatalf("%v %v %q", err, errs, target.uploads)
	}
}

// Videos Google refuses for now wait while photos go on, are not failures, and are
// tried again; a limit that does not lift ends the run with them still pending.
func TestRateLimitedVideosWait(t *testing.T) {
	oldWait, oldMax := LimitWait, LimitWaitMax
	LimitWait, LimitWaitMax = 2*time.Millisecond, 8*time.Millisecond
	t.Cleanup(func() { LimitWait, LimitWaitMax = oldWait, oldMax })
	videos := func(refusals int) (*fakeSource, []Item) {
		source := &fakeSource{files: map[string]string{"p1": jpg}, links: map[string][]backend.GunshotDownloadLink{"p1": {link("1.5.2.6", "p1")}}, limited: map[string]int{}}
		source.entries = []backend.GunshotLibraryItem{}
		items := []Item{}
		for i := range 15 { // More than would stop a run as failures.
			name := "v" + string(rune('a'+i))
			source.files[name] = mp4 + name
			source.links[name] = []backend.GunshotDownloadLink{link("1.5.3.5", name)}
			source.limited[name] = refusals
			items = append(items, Item{ID: name, MediaKeys: []string{name}, Name: name + ".mp4", Size: int64(len(mp4) + len(name)), SHA1: digest(mp4 + name), Video: true})
		}
		return source, append(items, Item{ID: "photo", MediaKeys: []string{"p1"}, Name: "p.jpg", Size: int64(len(jpg)), SHA1: digest(jpg)})
	}
	source, items := videos(1)
	target := &fakeTarget{}
	c := copier(t, source, target)
	c.Parallel = 3
	failed, limits, lifts := 0, 0, 0
	c.Report = func(r Result) {
		if r.Err != nil {
			failed++
		}
	}
	c.Limit = func(kind string, until time.Time) {
		if kind != "video" {
			t.Errorf("limited %s", kind)
		}
		if until.IsZero() {
			lifts++
		} else {
			limits++
		}
	}
	if err := c.Run(context.Background(), items); err != nil {
		t.Fatal(err)
	}
	if failed != 0 || len(target.uploads) != 16 || limits == 0 || lifts == 0 || len(c.Pending(items)) != 0 {
		t.Fatalf("failed %d uploads %d limits %d lifts %d pending %d", failed, len(target.uploads), limits, lifts, len(c.Pending(items)))
	}
	// The limit stays: the photo is copied and the videos are left for later.
	source, items = videos(1000)
	c = copier(t, source, &fakeTarget{})
	reported := 0
	c.Report = func(Result) { reported++ }
	var left *LimitedError
	if err := c.Run(context.Background(), items); !errors.As(err, &left) || left.Left != 15 || reported != 1 || len(c.Pending(items)) != 15 {
		t.Fatalf("%v, reported %d", err, reported)
	}
	// Stopping during a wait ends the run at once.
	LimitWait, LimitWaitMax = time.Hour, time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	c = copier(t, source, &fakeTarget{})
	if err := c.Run(ctx, items[:2]); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

// A Live Photo whose still is larger than the whole listed item is reported, not copied
// without its video.
func TestLivePhotoVideoIsNeverDropped(t *testing.T) {
	source := library()
	source.files["still"] = jpg + strings.Repeat("x", 100)
	source.stored = []string{source.files["still"]}
	l, _ := Scan(context.Background(), source, "s", func(int) {})
	target := &fakeTarget{}
	c := copier(t, source, target)
	var got error
	c.Report = func(r Result) { got = r.Err }
	if err := c.Run(context.Background(), l.Items[1:2]); err != nil || got == nil || !strings.Contains(got.Error(), "incomplete") || len(target.uploads) != 0 {
		t.Fatalf("%v %v %q", err, got, target.uploads)
	}
}

// Files that failed before and fail again at the source do not end the run, so what
// comes after them is still copied. Upload failures still do.
func TestKnownBadFilesDoNotStopTheRun(t *testing.T) {
	source := library()
	items := []Item{}
	for i := range FailureLimit + 3 {
		items = append(items, Item{ID: "bad" + string(rune('a'+i)), Name: "x.jpg", MediaKeys: []string{"none"}, Size: 1})
	}
	items = append(items, Item{ID: "good", Name: "p.jpg", MediaKeys: []string{"p1-again"}, Size: int64(len(jpg)), SHA1: digest(jpg)})
	target := &fakeTarget{}
	c := copier(t, source, target)
	c.Parallel = 1
	c.FailedBefore = func(id string) bool { return strings.HasPrefix(id, "bad") }
	if err := c.Run(context.Background(), items); err != nil || len(target.uploads) != 1 {
		t.Fatalf("%v %q", err, target.uploads)
	}
	// Failing for the first time, they still stop the run.
	c = copier(t, source, &fakeTarget{})
	c.Parallel = 1
	c.FailedBefore = func(string) bool { return false }
	if err := c.Run(context.Background(), items); !errors.Is(err, errStopped) {
		t.Fatal(err)
	}
	// So do uploads that fail, known or not.
	many := []Item{}
	for i := range FailureLimit + 3 {
		name := "u" + string(rune('a'+i))
		source.files[name] = jpg + name
		source.links[name] = []backend.GunshotDownloadLink{link("1.5.2.6", name)}
		many = append(many, Item{ID: name, Name: name + ".jpg", MediaKeys: []string{name}, Size: int64(len(jpg) + 2), SHA1: digest(jpg + name)})
	}
	c = copier(t, source, &fakeTarget{fail: func([]string) error { return errors.New("refused") }})
	c.Parallel = 1
	c.FailedBefore = func(string) bool { return true }
	if err := c.Run(context.Background(), many); !errors.Is(err, errStopped) {
		t.Fatal(err)
	}
}

// The report says what each address returns and what it agrees with, and what is gone.
func TestDiagnose(t *testing.T) {
	source := library()
	source.stored = []string{jpg + "!"}
	items := []Item{{ID: "x", Name: "IMG_1.jpg", MediaKeys: []string{"p1", "gone"}, Size: 99}}
	var report bytes.Buffer
	if err := Diagnose(context.Background(), source, items, filepath.Join(t.TempDir(), "w"), &report, func(string) {}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"IMG_1.jpg: 99 bytes listed", "entry 1: ", "first≠second", "1.5.2.6: download failed",
		"1.5.2.5: 10 bytes jpg; listed fingerprint ; Google: another file", "entry 2: no longer in the library"} {
		if !strings.Contains(report.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, report.String())
		}
	}
}

// A wrong listed fingerprint does not lose the file when the size is exactly the listed
// one; it is reported as unconfirmed. Any other size is still refused.
func TestExactSizeIsCopiedAsUnconfirmed(t *testing.T) {
	source := library()
	source.files["p1"] = strings.Repeat("J", len(jpg)) // Same size, other bytes.
	source.files["still"] = strings.Repeat("S", len(jpg+"2"))
	l, _ := Scan(context.Background(), source, "s", func(int) {})
	target := &fakeTarget{}
	c := copier(t, source, target)
	unconfirmed := map[string]bool{}
	c.Report = func(r Result) {
		if r.Err != nil {
			t.Error(r.Item.Name, r.Err)
		}
		unconfirmed[r.Item.Name] = r.Unconfirmed
	}
	if err := c.Run(context.Background(), l.Items); err != nil {
		t.Fatal(err)
	}
	if !unconfirmed["IMG_1.jpg"] || !unconfirmed["IMG_2.jpg"] || unconfirmed["IMG_3.MOV"] || len(target.uploads) != 3 {
		t.Fatalf("%v %q", unconfirmed, target.uploads)
	}
	// One byte short: refused, photo and Live Photo alike; an edited rendition of the
	// listed size is not taken for the original.
	source = library()
	source.files["p1"] = strings.Repeat("J", len(jpg)-1)
	source.files["edited"] = strings.Repeat("E", len(jpg))
	source.files["still"] = strings.Repeat("S", len(jpg+"2"))
	source.files["motion"] = mov[:len(mov)-1]
	l, _ = Scan(context.Background(), source, "s", func(int) {})
	target = &fakeTarget{}
	c = copier(t, source, target)
	failed := 0
	c.Report = func(r Result) {
		if r.Err != nil {
			failed++
		}
	}
	if err := c.Run(context.Background(), l.Items[:2]); err != nil || failed != 2 || len(target.uploads) != 0 {
		t.Fatalf("%v %d %q", err, failed, target.uploads)
	}
}
