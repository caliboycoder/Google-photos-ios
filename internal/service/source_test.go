package service

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	backend "app/backend"
)

type fakeLibrary struct {
	items []backend.GunshotLibraryItem
	files map[string]string // Link to content.
	links map[string][]string
	fail  error
	known map[string]string // Content Google recognises, to its media key.
}

func (f *fakeLibrary) List(_ context.Context, each func(backend.GunshotLibraryItem)) error {
	for _, i := range f.items {
		each(i)
	}
	return f.fail
}

func (f *fakeLibrary) DownloadLinks(_ context.Context, key string) ([]backend.GunshotDownloadLink, string, error) {
	var links []backend.GunshotDownloadLink
	for n, link := range f.links[key] {
		links = append(links, backend.GunshotDownloadLink{Field: []string{"1.5.2.6", "1.5.2.5"}[n%2], URL: link})
	}
	return links, "1{5}", nil
}

// FindByHash knows the files listed in known.
func (f *fakeLibrary) FindByHash(sum []byte) (string, error) {
	for content, key := range f.known {
		if h := sha1.Sum([]byte(content)); bytes.Equal(h[:], sum) {
			return key, nil
		}
	}
	return "", nil
}

func (f *fakeLibrary) Download(_ context.Context, link string, w io.Writer, max int64, progress func(int64, int64)) (int64, error) {
	content, ok := f.files[link]
	if !ok {
		return 0, errors.New("download failed with status 404")
	}
	if int64(len(content)) > max {
		return 0, errors.New("file is too large")
	}
	n, err := io.WriteString(w, content)
	progress(int64(n), int64(n))
	return int64(n), err
}

func libraryItem(key, content string, change func(*backend.GunshotLibraryItem)) backend.GunshotLibraryItem {
	hash := sha1.Sum([]byte(content))
	i := backend.GunshotLibraryItem{MediaKey: key, Name: "IMG_" + key + ".HEIC", Size: int64(len(content)), Taken: 5000,
		SHA1: hash[:], Hashes: map[string][]byte{"key": hash[:]}, Origin: 3, Location: true, Original: true}
	if change != nil {
		change(&i)
	}
	return i
}

func TestSourceTest(t *testing.T) {
	fakeExchange(t)
	jpeg := "\xff\xd8\xff original"
	movie := "\x00\x00\x00\x14ftypqt  movie"
	var zipped bytes.Buffer
	z := zip.NewWriter(&zipped)
	for name, content := range map[string]string{"IMG.HEIC": "still", "IMG.MOV": "video"} {
		w, _ := z.Create(name)
		io.WriteString(w, content)
	}
	z.Close()
	library := &fakeLibrary{
		items: []backend.GunshotLibraryItem{
			// The oldest photo has no location, so the next one is the better sample.
			libraryItem("nowhere", jpeg, func(i *backend.GunshotLibraryItem) { i.Location, i.Taken = false, 1000 }),
			libraryItem("photo", jpeg, func(i *backend.GunshotLibraryItem) { i.Taken = 2000 }),
			libraryItem("newer", jpeg, func(i *backend.GunshotLibraryItem) { i.Taken = 3000; i.QuotaBytes = 9 }),
			libraryItem("live", "still", func(i *backend.GunshotLibraryItem) { i.Motion = true }),
			libraryItem("video", movie, func(i *backend.GunshotLibraryItem) { i.Video, i.Name = true, "VID.MOV" }),
			libraryItem("huge", "x", func(i *backend.GunshotLibraryItem) { i.Video, i.Size, i.Taken = true, 1<<40, 1 }),
			libraryItem("bin", jpeg, func(i *backend.GunshotLibraryItem) { i.Trashed = true }),
		},
		links: map[string][]string{"photo": {"gone", "good"}, "live": {"zip"}, "video": {"edited", "page"}},
		files: map[string]string{"good": jpeg, "zip": zipped.String(), "edited": movie + " edited", "page": "<html>"},
		fail:  errors.New("request failed with status 500"),
		known: map[string]string{jpeg: "photo"},
	}
	old := openLibrary
	openLibrary = func(credential string) (librarySource, error) {
		if !strings.Contains(credential, "master-") {
			t.Errorf("credential %q", credential)
		}
		return library, nil
	}
	t.Cleanup(func() { openLibrary = old })
	e := newEngine(t, nil)
	dest := t.TempDir()
	request := map[string]any{"op": "remote_source_test", "secret": "token-p@example.com", "id": "t-1", "dest": dest}
	b, _ := json.Marshal(request)
	raw := e.HandleJSON(b, "settings")
	if strings.Contains(string(raw), "master-") {
		t.Fatalf("credential in reply: %s", raw)
	}
	r := call(t, e, "settings", request)
	if !r.OK {
		t.Fatalf("%+v", r)
	}
	var report sourceReport
	if err := json.Unmarshal(r.Data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Email != "p@example.com" || report.Listed != 7 || report.Photos != 3 || report.Live != 1 || report.Videos != 2 ||
		report.Trashed != 1 || report.Location != 5 || report.Partner != 6 || report.Charged != 1 || report.Oldest != 1 ||
		report.Newest != 5000 || report.Error == "" || len(report.Samples) != 3 {
		t.Fatalf("report %+v", report)
	}
	photo, live, video := report.Samples[0], report.Samples[1], report.Samples[2]
	// The sample says which hashes and what Google's answer agreed.
	if got := photo.Attempts[1]; got.Google != "this item" || len(got.Hashes) != 1 || got.Hashes[0] != "key" || got.Bytes != int64(len(jpeg)) ||
		photo.Agree != "first/key missing, second/key missing, first/second missing" || video.Attempts[0].Google != "not found" || video.Attempts[0].Brand != "qt  " {
		t.Fatalf("checks %+v %q %+v", got, photo.Agree, video.Attempts[0])
	}
	if !photo.Matched || photo.Taken != 2000 || photo.File != "photo.jpg" || len(photo.Attempts) != 2 || photo.Attempts[0].Error == "" {
		t.Fatalf("photo %+v", photo)
	}
	if !live.Matched || live.File != "live.heic" || len(live.Entries) != 2 || live.Entries[0].Match == live.Entries[1].Match {
		t.Fatalf("live %+v", live)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "live.heic")); string(b) != "still" {
		t.Fatalf("extracted %q", b)
	}
	if video.Matched || video.File != "video.mov" || video.Attempts[1].Type != "html" {
		t.Fatalf("video %+v", video)
	}
	left, _ := filepath.Glob(filepath.Join(dest, "*"))
	if len(left) != 3 {
		t.Fatalf("files %v", left)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "photo.jpg")); string(b) != jpeg {
		t.Fatal("kept file")
	}
	hashless := libraryItem("x", "listed", nil)
	if c := checkSum(&fakeLibrary{known: map[string]string{"bytes": "x"}}, &hashless, sum("bytes")); !c.Match || c.Google != "this item" || c.Hashes != nil {
		t.Fatalf("recognised by Google only: %+v", c)
	}
	// Nothing about the sign-in is kept, and nothing is queued or added.
	if len(e.copyCfg.Accounts) != 0 || len(e.state.Jobs) != 0 {
		t.Fatal("the test changed the queue or the copy accounts")
	}
	// Bad requests and a refused sign-in.
	for _, change := range []map[string]any{{"dest": "relative"}, {"dest": e.root}, {"id": ""}, {"secret": ""}, {"secret": "nonsense"}} {
		bad := map[string]any{}
		for k, v := range request {
			bad[k] = v
		}
		for k, v := range change {
			bad[k] = v
		}
		if r := call(t, e, "settings", bad); r.OK {
			t.Fatalf("accepted %v", change)
		}
	}
}

func sum(content string) []byte {
	h := sha1.Sum([]byte(content))
	return h[:]
}
