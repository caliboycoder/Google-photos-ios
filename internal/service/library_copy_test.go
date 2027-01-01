package service

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	backend "app/backend"

	"github.com/tqmane/gunshot/internal/librarycopy"
)

type fakePhotos struct {
	names []string
	hold  chan struct{} // When set, downloads wait here.
}

func content(name string) string { return "\xff\xd8\xff " + name }

func (f *fakePhotos) List(_ context.Context, each func(backend.GunshotLibraryItem)) error {
	for i, name := range f.names {
		h := sha1.Sum([]byte(content(name)))
		each(backend.GunshotLibraryItem{MediaKey: name, Name: name, Size: int64(len(content(name))), Taken: int64(i+1) * 1000,
			Hashes: map[string][]byte{"second": h[:]}})
	}
	return nil
}

func (f *fakePhotos) DownloadLinks(_ context.Context, key string) ([]backend.GunshotDownloadLink, error) {
	return []backend.GunshotDownloadLink{{Field: "1.5.2.6", URL: key}}, nil
}

func (f *fakePhotos) FindByHash([]byte) (string, error) { return "", nil }

func (f *fakePhotos) Download(ctx context.Context, link string, w io.Writer, _ int64, _ func(int64, int64)) (int64, error) {
	if f.hold != nil {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-f.hold:
		}
	}
	n, err := io.WriteString(w, content(link))
	return int64(n), err
}

type fakeAccount struct {
	mu   sync.Mutex
	got  []string
	fail bool
}

func (a *fakeAccount) Has(context.Context, []byte) (bool, error) { return false, nil }

func (a *fakeAccount) Upload(_ context.Context, paths []string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fail {
		return errors.New("refused")
	}
	b, err := os.ReadFile(paths[0])
	a.got = append(a.got, strings.TrimPrefix(string(b), content("")))
	return err
}

func (a *fakeAccount) sorted() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Sorted(slices.Values(a.got))
}

type status struct {
	Source, Mode, Problem, LastFailure           string
	Waiting                                      bool
	Listed, Total, Finished, Copied, Had, Failed int
	List                                         *struct{ Files, Photos int }
	Accounts                                     []struct {
		Email  string
		Copied int
	}
}

func libraryState(t *testing.T, e *Engine) status {
	t.Helper()
	r := call(t, e, "settings", map[string]any{"op": "library_status"})
	var s status
	if !r.OK || json.Unmarshal(r.Data, &s) != nil {
		t.Fatalf("status %+v", r)
	}
	return s
}

// settled waits until no scan or copy runs.
func settled(t *testing.T, e *Engine) status {
	t.Helper()
	for range 500 {
		if s := libraryState(t, e); s.Mode == "" {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("still running")
	return status{}
}

func run(t *testing.T, e *Engine, request map[string]any) {
	t.Helper()
	if r := call(t, e, "googlephotos", request); !r.OK {
		t.Fatalf("%v: %+v", request, r)
	}
}

func refused(t *testing.T, e *Engine, request map[string]any, kind string) {
	t.Helper()
	if r := call(t, e, "googlephotos", request); r.OK || (kind != "" && r.Error != kind) {
		t.Fatalf("%v: %+v", request, r)
	}
}

func libraryEngine(t *testing.T, photos *fakePhotos, accounts map[string]*fakeAccount) *Engine {
	t.Helper()
	fakeExchange(t)
	oldSource, oldTarget, oldPoll, oldDelay := openSource, openTarget, libraryPoll, librarycopy.RetryDelay
	librarycopy.RetryDelay = time.Millisecond
	openSource = func(credential string) (librarycopy.Source, error) {
		if !strings.Contains(credential, "source@example.com") {
			t.Errorf("credential %q", credential)
		}
		return photos, nil
	}
	openTarget = func(credential string) (librarycopy.Target, error) {
		for email, a := range accounts {
			if strings.Contains(credential, email) {
				return a, nil
			}
		}
		return nil, errors.New("unknown account")
	}
	libraryPoll = 5 * time.Millisecond
	t.Cleanup(func() {
		openSource, openTarget, libraryPoll, librarycopy.RetryDelay = oldSource, oldTarget, oldPoll, oldDelay
	})
	e := newEngine(t, nil)
	for email := range accounts {
		addCopyAccount(t, e, email)
	}
	return e
}

func TestLibraryCopy(t *testing.T) {
	b, c := &fakeAccount{}, &fakeAccount{}
	photos := &fakePhotos{names: []string{"1.jpg", "2.jpg", "3.jpg", "4.jpg", "5.jpg"}}
	e := libraryEngine(t, photos, map[string]*fakeAccount{"b@example.com": b, "c@example.com": c})
	refused(t, e, map[string]any{"op": "library_scan"}, "") // No source yet.
	refused(t, e, map[string]any{"op": "library_source_add", "secret": "token-B@example.com"}, "copy_source")
	refused(t, e, map[string]any{"op": "library_source_add", "secret": "nonsense"}, "")
	run(t, e, map[string]any{"op": "library_source_add", "secret": "token-source@example.com"})
	refused(t, e, map[string]any{"op": "copy_add", "secret": "token-source@example.com"}, "copy_source")
	both := []string{"b@example.com", "c@example.com"}
	refused(t, e, map[string]any{"op": "library_copy", "targets": both}, "") // Not read yet.
	reply := string(e.HandleJSON([]byte(`{"op":"library_status"}`), "settings"))
	if strings.Contains(reply, "master-") {
		t.Fatalf("credential in status: %s", reply)
	}
	// Nothing runs until the app is online.
	run(t, e, map[string]any{"op": "library_scan"})
	time.Sleep(30 * time.Millisecond)
	if s := libraryState(t, e); s.Mode != "scan" || !s.Waiting || s.Listed != 0 {
		t.Fatalf("offline %+v", s)
	}
	online(e)
	s := settled(t, e)
	if s.Problem != "" || s.List == nil || s.List.Files != 5 || s.Listed != 5 || len(s.Accounts) != 2 {
		t.Fatalf("scan %+v", s)
	}
	// Two files, newest first, to one account.
	run(t, e, map[string]any{"op": "library_copy", "targets": []string{"B@example.com"}, "max": 2, "newest": true})
	if s = settled(t, e); s.Total != 2 || s.Copied != 2 || s.Failed != 0 || !slices.Equal(b.sorted(), []string{"4.jpg", "5.jpg"}) || len(c.sorted()) != 0 {
		t.Fatalf("batch %+v %v", s, b.sorted())
	}
	// Then everything, to both: nothing is sent twice.
	run(t, e, map[string]any{"op": "library_copy", "targets": both})
	all := []string{"1.jpg", "2.jpg", "3.jpg", "4.jpg", "5.jpg"}
	if s = settled(t, e); s.Total != 5 || s.Copied != 5 || !slices.Equal(b.sorted(), all) || !slices.Equal(c.sorted(), all) {
		t.Fatalf("all %+v %v %v", s, b.sorted(), c.sorted())
	}
	if s.Accounts[0].Copied != 5 || s.Accounts[1].Copied != 5 {
		t.Fatalf("counts %+v", s.Accounts)
	}
	run(t, e, map[string]any{"op": "library_copy", "targets": both})
	if s = settled(t, e); s.Total != 0 || s.Finished != 0 {
		t.Fatalf("again %+v", s)
	}
	for _, bad := range []map[string]any{{"targets": []string{}}, {"targets": []string{"x@example.com"}},
		{"targets": []string{"source@example.com"}}, {"targets": both, "max": -1}} {
		bad["op"] = "library_copy"
		refused(t, e, bad, "")
	}
	// Removing the source forgets its list; what was copied stays known.
	run(t, e, map[string]any{"op": "library_source_remove"})
	if s = libraryState(t, e); s.Source != "" || s.List != nil {
		t.Fatalf("removed %+v", s)
	}
	run(t, e, map[string]any{"op": "library_source_add", "secret": "token-source@example.com"})
	run(t, e, map[string]any{"op": "library_scan"})
	if s = settled(t, e); s.Accounts[0].Copied != 5 {
		t.Fatalf("after signing in again %+v", s)
	}
}

func TestLibraryCopyWaitsStopsAndRemembersFailures(t *testing.T) {
	b := &fakeAccount{}
	photos := &fakePhotos{names: []string{"1.jpg", "2.jpg", "3.jpg"}}
	e := libraryEngine(t, photos, map[string]*fakeAccount{"b@example.com": b})
	online(e)
	run(t, e, map[string]any{"op": "library_source_add", "secret": "token-source@example.com"})
	run(t, e, map[string]any{"op": "library_scan"})
	settled(t, e)
	// A connection lost in the middle: the files wait and are not failures.
	photos.hold = make(chan struct{})
	copyAll := map[string]any{"op": "library_copy", "targets": []string{"b@example.com"}}
	run(t, e, copyAll)
	refused(t, e, copyAll, "") // One at a time.
	refused(t, e, map[string]any{"op": "library_scan"}, "")
	time.Sleep(30 * time.Millisecond)
	e.HandleJSON([]byte(`{"op":"conditions","online":false}`), "daemon")
	time.Sleep(50 * time.Millisecond)
	if s := libraryState(t, e); s.Mode != "copy" || !s.Waiting || s.Failed != 0 || s.Finished != 0 {
		t.Fatalf("offline %+v", s)
	}
	// Stopped by the user.
	run(t, e, map[string]any{"op": "library_stop"})
	if s := settled(t, e); s.Problem != "" || s.Finished != 0 || len(b.sorted()) != 0 {
		t.Fatalf("stopped %+v", s)
	}
	// Removing the account being copied to stops the copy.
	online(e)
	run(t, e, copyAll)
	run(t, e, map[string]any{"op": "copy_remove", "account": "b@example.com"})
	settled(t, e)
	addCopyAccount(t, e, "b@example.com")
	// Failures are reported.
	photos.hold, b.fail = nil, true
	run(t, e, map[string]any{"op": "library_copy", "targets": []string{"b@example.com"}, "max": 1})
	if s := settled(t, e); s.Failed != 1 || !strings.Contains(s.LastFailure, "1.jpg") || s.Accounts[0].Copied != 0 {
		t.Fatalf("failure %+v", s)
	}
	// And go last the next time.
	b.fail = false
	run(t, e, map[string]any{"op": "library_copy", "targets": []string{"b@example.com"}, "max": 1})
	if settled(t, e); !slices.Equal(b.sorted(), []string{"2.jpg"}) {
		t.Fatalf("order %v", b.sorted())
	}
	// Closing the engine ends a running copy.
	photos.hold = make(chan struct{})
	run(t, e, copyAll)
	done := make(chan struct{})
	go func() { e.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("close does not return")
	}
}
