package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	backend "app/backend"
)

// fakeExchange signs "token-<email>" in as that email.
func fakeExchange(t *testing.T) {
	t.Helper()
	old := copyExchange
	copyExchange = func(token string) (string, string, error) {
		email, ok := strings.CutPrefix(token, "token-")
		if !ok {
			return "", "", errors.New("Google rejected the oauth_token")
		}
		return email, "Email=" + email + "&Token=master-" + email, nil
	}
	t.Cleanup(func() { copyExchange = old })
}

func addCopyAccount(t *testing.T, e *Engine, email string) {
	t.Helper()
	r := call(t, e, "settings", map[string]any{"op": "copy_add", "secret": "token-" + email})
	if !r.OK {
		t.Fatalf("copy_add %s: %+v", email, r)
	}
	t.Cleanup(func() { backend.GunshotSetCopyCredential(copyName(email), "") })
}

// importCopy queues content for a copy account the way the app does.
func importCopy(t *testing.T, e *Engine, email, asset string, modified int64, content string) *Job {
	t.Helper()
	v, err := e.begin(Request{Account: copyName(email), Quality: "original", Copy: true, CopyKey: &CopyItem{asset, modified}, Timestamp: 500, Resources: []Resource{{Name: "IMG.JPG", Size: int64(len(content))}}}, "googlephotos")
	if err != nil {
		t.Fatal(err)
	}
	j := e.find(v.(map[string]any)["id"].(string))
	if err = e.appendChunk(j, Request{Index: 0, Offset: 0, Data: []byte(content)}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.seal(j); err != nil {
		t.Fatal(err)
	}
	return j
}

func copyLetters(t *testing.T, e *Engine, items ...CopyItem) string {
	t.Helper()
	v, err := e.copyStates(items)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(v.(map[string]any)["states"].([]string), ",")
}

func online(e *Engine) {
	e.HandleJSON([]byte(`{"op":"conditions","online":true,"wifi":true}`), "daemon")
}

func TestCopyAccountsAreSavedSeparately(t *testing.T) {
	fakeExchange(t)
	old := backend.AppConfig.Account
	backend.AppConfig.Account.Selected = "me@example.com"
	defer func() { backend.AppConfig.Account = old }()
	e := newEngine(t, nil)
	addCopyAccount(t, e, "b@example.com")
	addCopyAccount(t, e, "c@example.com")
	addCopyAccount(t, e, "B@Example.com") // Signing in again replaces, never duplicates.
	list := e.copyList()
	if got := list["accounts"].([]map[string]any); len(got) != 2 || got[0]["name"] != "copy:b@example.com" {
		t.Fatalf("accounts %+v", got)
	}
	// The backup account cannot receive copies, and a bad sign-in adds nothing.
	for token, want := range map[string]string{"token-ME@example.com": "copy_self", "nonsense": "operation_failed"} {
		if r := call(t, e, "settings", map[string]any{"op": "copy_add", "secret": token}); r.OK || r.Error != want {
			t.Fatalf("%s: %+v", token, r)
		}
	}
	// Never in the account store, and the selected account is unchanged.
	if len(backend.AppConfig.Account.Credentials) != len(old.Credentials) || backend.AppConfig.Account.Selected != "me@example.com" {
		t.Fatalf("account store changed: %+v", backend.AppConfig.Account)
	}
	// The secret stays out of every reply and the file is private.
	reply := string(e.HandleJSON([]byte(`{"op":"copy_list"}`), "settings"))
	if strings.Contains(reply, "master-") {
		t.Fatalf("credential in reply: %s", reply)
	}
	if info, err := os.Stat(e.copyConfigPath()); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("config mode: %v %v", info, err)
	}
	e.Close()
	next, err := Open(e.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(next.copyCfg.Accounts) != 2 {
		t.Fatalf("after restart %+v", next.copyCfg.Accounts)
	}
	if api, err := backend.NewApi(backend.ApiOptions{Account: "copy:c@example.com"}); err != nil || api == nil {
		t.Fatalf("upload client for a copy account: %v", err)
	}
	if _, err := next.copyRemove("c@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.NewApi(backend.ApiOptions{Account: "copy:c@example.com"}); err == nil {
		t.Fatal("removed account still has a credential")
	}
	// A damaged file is kept aside, not overwritten.
	next.Close()
	if err := os.WriteFile(next.copyConfigPath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	again, err := Open(e.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(again.copyConfigPath() + ".damaged"); err != nil || len(again.copyCfg.Accounts) != 0 {
		t.Fatalf("damaged configuration: %v %+v", err, again.copyCfg)
	}
}

func TestCopyImportRules(t *testing.T) {
	fakeExchange(t)
	e := newEngine(t, nil)
	addCopyAccount(t, e, "b@example.com")
	good := Request{Account: "copy:b@example.com", Quality: "original", Copy: true, CopyKey: &CopyItem{"A/L0/001", 1}, Resources: []Resource{{Name: "a.jpg", Size: 1}}}
	bad := []Request{}
	for _, change := range []func(*Request){
		func(r *Request) { r.Copy = false },
		func(r *Request) { r.Account = "copy:unknown@example.com" },
		func(r *Request) { r.Account = "a@example.com" },
		func(r *Request) { r.Quality = "saver" },
		func(r *Request) { r.Asset = "A/L0/001" },
		func(r *Request) { r.CopyKey = nil },
		func(r *Request) { r.CopyKey = &CopyItem{"", 1} },
		func(r *Request) { r.Reupload = true },
	} {
		r := good
		change(&r)
		bad = append(bad, r)
	}
	for i, r := range bad {
		if _, err := e.begin(r, "googlephotos"); err == nil {
			t.Fatalf("accepted bad request %d: %+v", i, r)
		}
	}
	if len(e.state.Jobs) != 0 {
		t.Fatal("a refused request left a job")
	}
	if _, err := e.begin(good, "googlephotos"); err != nil {
		t.Fatal(err)
	}
}

// Copies never count as the main account's uploads, the main account goes first, and a
// finished copy leaves the queue but stays known.
func TestCopiesUploadAfterTheMainAccountAndAreRemembered(t *testing.T) {
	fakeExchange(t)
	var mu sync.Mutex
	var order []string
	runner := func(_ context.Context, paths []string, account, quality string, _ func(Progress)) (string, error) {
		b, _ := os.ReadFile(paths[0])
		mu.Lock()
		order = append(order, account+"/"+quality+"/"+string(b))
		mu.Unlock()
		return "key-" + account, nil
	}
	e := newEngine(t, runner)
	addCopyAccount(t, e, "b@example.com")
	addCopyAccount(t, e, "c@example.com")
	toB := importCopy(t, e, "b@example.com", "A/L0/001", 10, "photo")
	toC := importCopy(t, e, "c@example.com", "A/L0/001", 10, "photo")
	// The same media for the main account: queued on its own, not merged with the copies.
	v, err := e.begin(Request{Account: "a@example.com", Quality: "original", Asset: "A/L0/001", Timestamp: 500, Resources: []Resource{{Name: "IMG.JPG", Size: 5}}}, "photos")
	if err != nil {
		t.Fatal(err)
	}
	mine := e.find(v.(map[string]any)["id"].(string))
	if err := e.appendChunk(mine, Request{Data: []byte("photo")}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.seal(mine); err != nil {
		t.Fatal(err)
	}
	if mine.State != "pending" || toB.State != "pending" || toC.State != "pending" {
		t.Fatalf("states %s %s %s", mine.State, toB.State, toC.State)
	}
	item := CopyItem{"A/L0/001", 10}
	if got := copyLetters(t, e, item, CopyItem{"A/L0/001", 11}, CopyItem{"other", 10}); got != "qq,..,.." {
		t.Fatalf("queued states %q", got)
	}
	page, _ := e.assetPage(0)
	if items := page.(map[string]any)["items"].([]map[string]any); len(items) != 1 || items[0]["a"] != "A/L0/001" {
		t.Fatalf("history for the library tools lists copies: %v", items)
	}
	online(e)
	for i := 0; i < 3; i++ {
		e.Tick()
		waitIdle(t, e)
	}
	want := []string{"a@example.com/original/photo", "copy:b@example.com/original/photo", "copy:c@example.com/original/photo"}
	if strings.Join(order, " ") != strings.Join(want, " ") {
		t.Fatalf("upload order %v", order)
	}
	if e.find(toB.ID) != nil || e.find(toC.ID) != nil || e.find(mine.ID) == nil {
		t.Fatal("finished copies must leave the queue; the main account's job stays")
	}
	if got := copyLetters(t, e, item); got != "cc" {
		t.Fatalf("copied states %q", got)
	}
	if len(e.uploadedList) != 1 || e.uploadedList[0].Account != "a@example.com" {
		t.Fatalf("library records %+v", e.uploadedList)
	}
	// The copies survive clearing history and a restart, and are never sent again.
	e.HandleJSON([]byte(`{"op":"clear_completed"}`), "settings")
	e.Close()
	next, err := Open(e.root, runner)
	if err != nil {
		t.Fatal(err)
	}
	if got := copyLetters(t, next, item); got != "cc" {
		t.Fatalf("after restart %q", got)
	}
	same := importCopy(t, next, "b@example.com", "A/L0/001", 10, "photo")
	moved := importCopy(t, next, "b@example.com", "B/L0/002", 7, "photo")
	if same.State != "cancelled" || moved.State != "cancelled" {
		t.Fatalf("sent twice: %s %s", same.State, moved.State)
	}
	if got := copyLetters(t, next, CopyItem{"B/L0/002", 7}); got != "c." {
		t.Fatalf("absorbed item %q", got)
	}
}

// A failed copy shows as failed, a new import replaces it, and another name for the same
// waiting media shares its state.
func TestCopyRetriesAndAliases(t *testing.T) {
	fakeExchange(t)
	fail := true
	e := newEngine(t, func(context.Context, []string, string, string, func(Progress)) (string, error) {
		if fail {
			return "", errors.New("refused")
		}
		return "key", nil
	})
	addCopyAccount(t, e, "b@example.com")
	e.state.Options.Retries = 0
	first := importCopy(t, e, "b@example.com", "A", 1, "data")
	alias := importCopy(t, e, "b@example.com", "A-copy", 1, "data")
	if alias.State != "cancelled" || len(first.CopyKeys) != 2 {
		t.Fatalf("alias %s %v", alias.State, first.CopyKeys)
	}
	online(e)
	e.Tick()
	waitIdle(t, e)
	items := []CopyItem{{"A", 1}, {"A-copy", 1}}
	if got := copyLetters(t, e, items...); got != "f,f" {
		t.Fatalf("failed states %q", got)
	}
	if n := e.copyList()["accounts"].([]map[string]any)[0]["failed"]; n != 1 {
		t.Fatalf("failed count %v", n)
	}
	fail = false
	again := importCopy(t, e, "b@example.com", "A", 1, "data")
	if first.State != "cancelled" || again.State != "pending" {
		t.Fatalf("retry import: %s %s", first.State, again.State)
	}
	e.Tick()
	waitIdle(t, e)
	if got := copyLetters(t, e, CopyItem{"A", 1}); got != "c" {
		t.Fatalf("after retry %q", got)
	}
}

func TestCopyRemoveCancelAndSettings(t *testing.T) {
	fakeExchange(t)
	release := make(chan struct{})
	e := newEngine(t, func(ctx context.Context, _ []string, _, _ string, _ func(Progress)) (string, error) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
			return "key", nil
		}
	})
	if _, err := e.copySettings(true, 100); err == nil {
		t.Fatal("automatic copying without an account")
	}
	addCopyAccount(t, e, "b@example.com")
	addCopyAccount(t, e, "c@example.com")
	for _, step := range []struct {
		auto  bool
		since int64
		want  int64
	}{{true, 100, 100}, {true, 200, 100}, {false, 300, 100}, {true, 400, 400}} {
		if _, err := e.copySettings(step.auto, step.since); err != nil {
			t.Fatal(err)
		}
		if e.copyCfg.Auto != step.auto || e.copyCfg.Since != step.want {
			t.Fatalf("settings %+v after %+v", e.copyCfg, step)
		}
	}
	mine := importTest(t, e, "original")
	running := importCopy(t, e, "b@example.com", "A", 1, "one")
	importCopy(t, e, "c@example.com", "A", 1, "one")
	mine.State = "completed"
	online(e)
	e.Tick() // The copy for b is uploading.
	if r := call(t, e, "settings", map[string]any{"op": "copy_remove", "account": "b@example.com"}); !r.OK {
		t.Fatalf("remove: %+v", r)
	}
	waitIdle(t, e)
	if e.find(running.ID) != nil {
		t.Fatal("removed account's upload still queued")
	}
	if _, err := os.Stat(e.jobDir(running.ID)); !os.IsNotExist(err) {
		t.Fatal("its staged file was kept")
	}
	if got := copyLetters(t, e, CopyItem{"A", 1}); got != "q" {
		t.Fatalf("the other account keeps its copy: %q", got)
	}
	if _, err := e.copyRemove("b@example.com"); err == nil {
		t.Fatal("removed an unknown account")
	}
	if r := call(t, e, "settings", map[string]any{"op": "copy_cancel"}); !r.OK {
		t.Fatalf("cancel: %+v", r)
	}
	if len(e.state.Jobs) != 1 || e.find(mine.ID) == nil {
		t.Fatalf("copy_cancel removed more than copies: %d", len(e.state.Jobs))
	}
	if _, err := e.copyRemove("c@example.com"); err != nil || e.copyCfg.Auto {
		t.Fatalf("automatic copying stays on without accounts: %v %+v", err, e.copyCfg)
	}
	close(release)
}

func TestCopyStatesLimits(t *testing.T) {
	fakeExchange(t)
	e := newEngine(t, nil)
	for i := 0; i < maxCopyAccts; i++ {
		addCopyAccount(t, e, fmt.Sprintf("u%d@example.com", i))
	}
	if r := call(t, e, "settings", map[string]any{"op": "copy_add", "secret": "token-more@example.com"}); r.OK {
		t.Fatal("more accounts than the limit")
	}
	items := make([]CopyItem, CopyStatesMax)
	for i := range items {
		items[i] = CopyItem{fmt.Sprintf("%x/L0/001", sha256.Sum256([]byte{byte(i)}))[:44], 1_700_000_000}
	}
	req, _ := json.Marshal(Request{Op: "copy_states", CopyItems: items})
	reply := e.HandleJSON(req, "settings")
	if len(req) > MaxMessage || strings.Contains(string(reply), `"ok":false`) {
		t.Fatalf("largest request: %d bytes, %s", len(req), reply[:min(len(reply), 200)])
	}
	for _, bad := range [][]CopyItem{nil, make([]CopyItem, CopyStatesMax+1), {{"", 1}}} {
		if _, err := e.copyStates(bad); err == nil {
			t.Fatalf("accepted %d items", len(bad))
		}
	}
	// Ledger lines that are damaged are skipped.
	if !e.recordCopied([]fileKey{copyKey("copy:u0@example.com", "asset", "x@1")}) {
		t.Fatal("record")
	}
	raw, _ := os.ReadFile(filepath.Join(e.root, "copied.txt"))
	os.WriteFile(filepath.Join(e.root, "copied.txt"), append([]byte("zz\n\n"), raw...), 0600)
	e.Close()
	next, err := Open(e.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := copyLetters(t, next, CopyItem{"x", 1}); got[0] != 'c' {
		t.Fatalf("after damaged lines %q", got)
	}
}

// What the user takes off the queue is not queued again by automatic copying, but a failed
// import (the importer cancels it) is tried again.
func TestCopiesRemovedByTheUserStayRemoved(t *testing.T) {
	fakeExchange(t)
	e := newEngine(t, nil)
	addCopyAccount(t, e, "b@example.com")
	one := importCopy(t, e, "b@example.com", "one", 1, "1")
	importCopy(t, e, "b@example.com", "two", 1, "2")
	three := importCopy(t, e, "b@example.com", "three", 1, "3")
	importCopy(t, e, "b@example.com", "four", 1, "4")
	v, err := e.begin(Request{Account: "copy:b@example.com", Quality: "original", Copy: true, CopyKey: &CopyItem{"five", 1}, Resources: []Resource{{Name: "a", Size: 1}}}, "googlephotos")
	if err != nil {
		t.Fatal(err)
	}
	items := []CopyItem{{"one", 1}, {"two", 1}, {"three", 1}, {"four", 1}, {"five", 1}}
	run := func(request map[string]any) {
		t.Helper()
		if r := call(t, e, "googlephotos", request); !r.OK {
			t.Fatalf("%v: %+v", request, r)
		}
	}
	run(map[string]any{"op": "cancel", "id": v.(map[string]any)["id"]}) // Failed import.
	run(map[string]any{"op": "cancel", "id": one.ID})
	three.State = "failed"
	run(map[string]any{"op": "clear_failed"})
	run(map[string]any{"op": "clear_completed"})
	if got := copyLetters(t, e, items...); got != "f,q,f,q,." {
		t.Fatalf("states %q", got)
	}
	run(map[string]any{"op": "copy_cancel"})
	if got := copyLetters(t, e, items...); got != "f,f,f,f,." {
		t.Fatalf("after copy_cancel %q", got)
	}
	again := importCopy(t, e, "b@example.com", "one", 1, "1") // "Copy all" sends it again.
	if got := copyLetters(t, e, items[0]); again.State != "pending" || got != "q" {
		t.Fatalf("resend: %s %q", again.State, got)
	}
	run(map[string]any{"op": "clear_all"})
	e.Close()
	next, err := Open(e.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := copyLetters(t, next, items...); got != "f,f,f,f,." {
		t.Fatalf("after restart %q", got)
	}
}

// Signing in again retries what the old sign-in could not upload.
func TestSigningInAgainRetriesFailedCopies(t *testing.T) {
	fakeExchange(t)
	e := newEngine(t, nil)
	addCopyAccount(t, e, "b@example.com")
	addCopyAccount(t, e, "c@example.com")
	toB := importCopy(t, e, "b@example.com", "A", 1, "data")
	other := importCopy(t, e, "c@example.com", "A", 1, "data")
	for _, j := range []*Job{toB, other} {
		j.State, j.Error, j.Attempts = "failed", "upload_failed_check_account_and_network", 4
	}
	addCopyAccount(t, e, "b@example.com")
	if toB.State != "pending" || toB.Attempts != 0 || other.State != "failed" {
		t.Fatalf("after signing in again: %s %d %s", toB.State, toB.Attempts, other.State)
	}
}
