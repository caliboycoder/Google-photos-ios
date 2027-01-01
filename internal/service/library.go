package service

// Copying a Google Photos library in the app: the account the photos come from (only
// read) signs in once, its photo list is read, and any number of files at a time are
// downloaded, uploaded to the copy accounts that lack them and deleted (the same code as
// the Mac tool, internal/librarycopy). The work runs in the engine and follows the upload
// settings (Wi-Fi only, charging only, pause).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	backend "app/backend"

	"github.com/tqmane/gunshot/internal/librarycopy"
)

// openSource and openTarget reach Google; tests replace them.
var (
	openSource  = func(credential string) (librarycopy.Source, error) { return backend.GunshotOpenLibrary(credential) }
	openTarget  = func(credential string) (librarycopy.Target, error) { return backend.GunshotOpenSession(credential) }
	libraryPoll = time.Second
)

const libraryParallel = 2

// libraryRun is the scan or copy that is running, and what the last one did.
type libraryRun struct {
	mu     sync.Mutex
	mode   string // "", "scan" or "copy".
	cancel context.CancelFunc
	// Targets of the running copy.
	targets []string
	listed  int
	// Of a copy: items chosen and what happened to them; bytes downloaded.
	total, finished, copied, had, failed int
	bytes                                int64
	waiting                              bool
	// Why the last run ended early, and the last failed item.
	problem, lastFailure string
	// Google limits downloads at the moment; postponed items were left because of it.
	limited   bool
	postponed int
	// Names of files copied that only their size vouches for (the first ones).
	unconfirmed []string
	// The photo list of the source account and each account's record of what it has, read
	// from their files once.
	list    *librarycopy.Library
	records map[string]*librarycopy.Ledger
}

func libraryOp(op string) bool {
	return strings.HasPrefix(op, "library_")
}

func (e *Engine) libraryFile(kind, account string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(account)))
	return filepath.Join(e.root, "library-"+kind+"-"+hex.EncodeToString(sum[:8]))
}

func (e *Engine) libraryWork() string { return filepath.Join(e.root, "library-work") }

func (e *Engine) handleLibrary(r Request) (any, error) {
	if e.nativeRelay != nil {
		return nil, errRequest
	}
	switch r.Op {
	case "library_status":
		return e.libraryStatus(), nil
	case "library_source_add":
		return e.librarySourceAdd(r)
	case "library_source_remove":
		return nil, e.librarySourceRemove()
	case "library_scan":
		return nil, e.libraryScan()
	case "library_copy":
		return nil, e.libraryCopy(r)
	case "library_stop":
		e.stopLibrary()
		return nil, nil
	}
	return nil, errRequest
}

// source returns the account the library is copied from; "" without one.
func (e *Engine) source() (email, credential string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s := e.copyCfg.Source; s != nil {
		return s.Email, s.Credential
	}
	return "", ""
}

// librarySourceAdd signs in the account to copy from (network; without e.mu).
func (e *Engine) librarySourceAdd(r Request) (any, error) {
	if len(r.Secret) == 0 || len(r.Secret) > 8192 {
		return nil, errRequest
	}
	email, credential, err := copyExchange(r.Secret)
	if err != nil {
		return nil, errors.New("sign-in failed")
	}
	if email == "" || len(email) > 320 || strings.ContainsAny(email, "\r\n\x00 ") {
		return nil, errRequest
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopped {
		return nil, errors.New("engine stopped")
	}
	if e.copyAccountFor(copyName(email)) {
		return nil, errCopySource
	}
	previous := e.copyCfg.Source
	if previous == nil || !strings.EqualFold(previous.Email, email) {
		e.stopLibrary()
	}
	e.copyCfg.Source = &copyAccount{email, credential}
	if err := e.saveCopyConfig(); err != nil {
		e.copyCfg.Source = previous
		return nil, err
	}
	return map[string]any{"email": email}, nil
}

func (e *Engine) librarySourceRemove() error {
	e.stopLibrary()
	e.mu.Lock()
	defer e.mu.Unlock()
	previous := e.copyCfg.Source
	if previous == nil {
		return nil
	}
	e.copyCfg.Source = nil
	if err := e.saveCopyConfig(); err != nil {
		e.copyCfg.Source = previous
		return err
	}
	// The photo list holds file names; what was copied where is kept.
	_ = os.Remove(e.libraryFile("list", previous.Email))
	e.lib.mu.Lock()
	e.lib.list = nil
	e.lib.mu.Unlock()
	return nil
}

// ledger returns the one record kept in the file of this kind for account.
func (e *Engine) ledger(kind, account string) (*librarycopy.Ledger, error) {
	path := e.libraryFile(kind, account)
	e.lib.mu.Lock()
	defer e.lib.mu.Unlock()
	if l := e.lib.records[path]; l != nil {
		return l, nil
	}
	l, err := librarycopy.OpenLedger(path)
	if err != nil {
		return nil, err
	}
	if e.lib.records == nil {
		e.lib.records = map[string]*librarycopy.Ledger{}
	}
	e.lib.records[path] = l
	return l, nil
}

// photoList returns the source's photo list, or nil when it was not read yet.
func (e *Engine) photoList(email string) *librarycopy.Library {
	e.lib.mu.Lock()
	defer e.lib.mu.Unlock()
	if e.lib.list == nil || e.lib.list.Account != email {
		list, err := librarycopy.LoadLibrary(e.libraryFile("list", email))
		if err != nil || list.Account != email {
			return nil
		}
		e.lib.list = list
	}
	return e.lib.list
}

func (e *Engine) stopLibrary() {
	e.lib.mu.Lock()
	defer e.lib.mu.Unlock()
	if e.lib.cancel != nil {
		e.lib.cancel()
	}
}

// startLibrary runs f in the background as the one scan or copy.
func (e *Engine) startLibrary(mode string, targets []string, total int, f func(context.Context) error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopped || e.fault {
		return errRequest
	}
	e.lib.mu.Lock()
	defer e.lib.mu.Unlock()
	if e.lib.mode != "" {
		return errRequest
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &e.lib
	l.mode, l.cancel, l.targets, l.total = mode, cancel, targets, total
	l.listed, l.finished, l.copied, l.had, l.failed, l.bytes = 0, 0, 0, 0, 0, 0
	l.waiting, l.problem, l.lastFailure = false, "", ""
	l.limited, l.postponed, l.unconfirmed = false, 0, nil
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer cancel()
		err := f(ctx)
		l.mu.Lock()
		defer l.mu.Unlock()
		var later *librarycopy.LimitedError
		if errors.As(err, &later) {
			l.postponed = later.Left
		} else if err != nil && !errors.Is(err, context.Canceled) {
			l.problem = short(err.Error(), 300)
		}
		l.mode, l.cancel, l.targets, l.waiting, l.limited = "", nil, nil, false, false
	}()
	return nil
}

func short(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "")
	}
	return s
}

func (e *Engine) libraryScan() error {
	email, credential := e.source()
	if email == "" {
		return errRequest
	}
	return e.startLibrary("scan", nil, 0, func(ctx context.Context) error {
		if err := e.libraryGateWait(ctx); err != nil {
			return err
		}
		source, err := openSource(credential)
		if err != nil {
			return err
		}
		list, err := librarycopy.Scan(ctx, source, email, func(listed int) {
			e.lib.mu.Lock()
			e.lib.listed = listed
			e.lib.mu.Unlock()
		})
		if err != nil {
			return err
		}
		// Not for an account removed or replaced meanwhile.
		if current, _ := e.source(); current != email || ctx.Err() != nil {
			return context.Canceled
		}
		if err := list.Save(e.libraryFile("list", email)); err != nil {
			return err
		}
		e.lib.mu.Lock()
		e.lib.list = list
		e.lib.mu.Unlock()
		return nil
	})
}

// mayCopy applies the upload settings and the app's state to copying.
func (e *Engine) mayCopy() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	o := e.state.Options
	return !e.stopped && !e.fault && e.online && !o.Paused && (!o.WiFiOnly || e.wifi) && (!o.ChargingOnly || e.charging)
}

// libraryGateWait waits until copying is allowed.
func (e *Engine) libraryGateWait(ctx context.Context) error {
	for !e.mayCopy() {
		e.lib.mu.Lock()
		e.lib.waiting = true
		e.lib.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(libraryPoll):
		}
	}
	e.lib.mu.Lock()
	e.lib.waiting = false
	e.lib.mu.Unlock()
	return ctx.Err()
}

// libraryGate lets one item run while copying is allowed and cuts it off when it stops
// being allowed (for example Wi-Fi lost with "Wi-Fi only").
func (e *Engine) libraryGate(ctx context.Context) (context.Context, func() bool, func()) {
	_ = e.libraryGateWait(ctx)
	item, cancel := context.WithCancel(ctx)
	var mu sync.Mutex
	cut := false
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-item.Done():
				return
			case <-time.After(libraryPoll):
			}
			if !e.mayCopy() {
				mu.Lock()
				cut = true
				mu.Unlock()
				cancel()
				return
			}
		}
	}()
	return item, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return cut || !e.mayCopy()
		}, func() {
			cancel()
			<-stopped
		}
}

// libraryCopy copies up to r.Max files (0: all) that the accounts in r.Targets lack.
func (e *Engine) libraryCopy(r Request) error {
	email, credential := e.source()
	if email == "" || len(r.Targets) == 0 || len(r.Targets) > maxCopyAccts || r.Max < 0 {
		return errRequest
	}
	list := e.photoList(email)
	if list == nil {
		return errRequest
	}
	var names []string
	var credentials []string
	e.mu.Lock()
	for _, a := range e.copyCfg.Accounts {
		if slices.ContainsFunc(r.Targets, func(t string) bool { return strings.EqualFold(t, a.Email) }) {
			names = append(names, a.Email)
			credentials = append(credentials, a.Credential)
		}
	}
	e.mu.Unlock()
	if len(names) != len(r.Targets) || slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, email) }) {
		return errRequest
	}
	source, err := openSource(credential)
	if err != nil {
		return err
	}
	copier := &librarycopy.Copier{Source: source, Work: e.libraryWork(), Parallel: libraryParallel,
		Location: librarycopy.AddLocationMP4, Gate: e.libraryGate,
		FreeSpace: func() (int64, error) {
			var st syscall.Statfs_t
			if err := syscall.Statfs(e.root, &st); err != nil {
				return 0, err
			}
			return int64(st.Bavail) * int64(st.Bsize), nil
		}}
	for i, name := range names {
		target, err := openTarget(credentials[i])
		if err != nil {
			return err
		}
		done, err := e.ledger("done", name)
		if err != nil {
			return err
		}
		copier.Accounts = append(copier.Accounts, librarycopy.Account{Name: name, Target: target, Done: done})
	}
	failedBefore, err := e.ledger("failed", email)
	if err != nil {
		return err
	}
	pending := copier.Pending(list.Items)
	if r.Newest {
		slices.Reverse(pending)
	}
	librarycopy.FailedLast(pending, failedBefore)
	copier.FailedBefore = failedBefore.Has
	if r.Max > 0 && int64(len(pending)) > r.Max {
		pending = pending[:r.Max]
	}
	copier.Report = func(result librarycopy.Result) {
		e.lib.mu.Lock()
		defer e.lib.mu.Unlock()
		l := &e.lib
		l.finished++
		l.bytes += result.Bytes
		if result.Unconfirmed && len(result.Copied) > 0 && len(l.unconfirmed) < 20 {
			l.unconfirmed = append(l.unconfirmed, short(result.Item.Name, 80))
		}
		switch {
		case result.Err != nil:
			l.failed++
			l.lastFailure = short(result.Item.Name+": "+result.Err.Error(), 300)
			_ = failedBefore.Add(result.Item.ID)
		case len(result.Copied) > 0:
			l.copied++
		default:
			l.had++
		}
	}
	copier.Limit = func(_ string, until time.Time) {
		e.lib.mu.Lock()
		defer e.lib.mu.Unlock()
		e.lib.limited = !until.IsZero()
	}
	return e.startLibrary("copy", names, len(pending), func(ctx context.Context) error {
		return copier.Run(ctx, pending)
	})
}

func (e *Engine) libraryStatus() map[string]any {
	email, _ := e.source()
	e.mu.Lock()
	var names []string
	for _, a := range e.copyCfg.Accounts {
		names = append(names, a.Email)
	}
	e.mu.Unlock()
	var list *librarycopy.Library
	if email != "" {
		list = e.photoList(email)
	}
	accounts := []map[string]any{}
	for _, name := range names {
		copied := 0
		if list != nil {
			if done, err := e.ledger("done", name); err == nil {
				for _, item := range list.Items {
					if done.Has(item.ID) {
						copied++
					}
				}
			}
		}
		accounts = append(accounts, map[string]any{"email": name, "copied": copied})
	}
	status := map[string]any{"source": email, "accounts": accounts}
	if list != nil {
		photos, videos, live, _, size := list.Totals()
		status["list"] = map[string]any{"files": len(list.Items), "photos": photos, "videos": videos, "live": live,
			"size": size, "scanned": list.Scanned.Unix()}
	}
	e.lib.mu.Lock()
	defer e.lib.mu.Unlock()
	l := &e.lib
	status["mode"], status["listed"], status["waiting"] = l.mode, l.listed, l.waiting
	status["total"], status["finished"], status["copied"], status["had"], status["failed"] = l.total, l.finished, l.copied, l.had, l.failed
	status["bytes"], status["problem"], status["lastFailure"] = l.bytes, l.problem, l.lastFailure
	status["limited"], status["postponed"] = l.limited, l.postponed
	status["unconfirmed"] = slices.Clone(l.unconfirmed)
	return status
}
