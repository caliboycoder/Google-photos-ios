package service

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	backend "app/backend"
)

// Copy to other accounts: the app queues the same originals again for each copy account.
// Such a job belongs to the account "copy:<email>", so it never mixes with the main
// account's history, dedup or library records. What was copied is remembered in its own
// ledger, and finished copy jobs leave the queue, so clearing history changes nothing and
// thousands of copies do not slow the queue down.

const (
	copyPrefix   = "copy:"
	maxCopyAccts = 10
	// CopyStatesMax is the most items per "copy_states" request.
	CopyStatesMax = 100
	maxCopyKeys   = 16
	// skipMark starts the ledger line of something removed from the queue.
	skipMark = "-"
)

// CopyItem names one library item the app may copy: its identifier and modification time.
type CopyItem struct {
	Asset    string `json:"a"`
	Modified int64  `json:"m"`
}

type copyAccount struct {
	Email      string `json:"email"`
	Credential string `json:"credential"`
}

type copyConfig struct {
	Accounts []copyAccount `json:"accounts"`
	// Auto: copy new photos and videos as they appear; Since is when it was turned on.
	Auto  bool  `json:"auto"`
	Since int64 `json:"since"`
	// Source is the account whose library is copied (library.go); it is only read.
	Source *copyAccount `json:"source,omitempty"`
}

// copyExchange signs a new copy account in; tests replace it.
var copyExchange = func(token string) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	return backend.GunshotExchangeCopyAccount(ctx, token)
}

func copyName(email string) string { return copyPrefix + strings.ToLower(email) }

func (e *Engine) copyConfigPath() string { return filepath.Join(e.root, "copy-accounts.json") }
func (e *Engine) copyLedgerPath() string { return filepath.Join(e.root, "copied.txt") }

// copyKey identifies something copied to an account: kind "asset" (identifier and
// modification time) or "content" (the job fingerprint).
func copyKey(name, kind, value string) fileKey {
	h := sha256.New()
	fmt.Fprintf(h, "copy1\x00%s\x00%s\x00%s", name, kind, value)
	var k fileKey
	copy(k[:], h.Sum(nil))
	return k
}

func copyItemValue(asset string, modified int64) string {
	return fmt.Sprintf("%s@%d", asset, modified)
}

// loadCopy runs at open. A damaged configuration is kept aside rather than overwritten.
func (e *Engine) loadCopy() {
	e.copied, e.skipped = map[fileKey]struct{}{}, map[fileKey]struct{}{}
	e.copyCfg = copyConfig{}
	if b, err := os.ReadFile(e.copyConfigPath()); err == nil {
		var c copyConfig
		if json.Unmarshal(b, &c) == nil {
			e.copyCfg = c
		} else {
			_ = os.Rename(e.copyConfigPath(), e.copyConfigPath()+".damaged")
		}
	}
	for _, a := range e.copyCfg.Accounts {
		backend.GunshotSetCopyCredential(copyName(a.Email), a.Credential)
	}
	f, err := os.Open(e.copyLedgerPath())
	if err != nil {
		return
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 256), 256)
	for scanner.Scan() {
		var k fileKey
		line, removed := strings.CutPrefix(strings.TrimSpace(scanner.Text()), skipMark)
		if b, err := hex.DecodeString(line); err == nil && len(b) == len(k) {
			copy(k[:], b)
			if removed {
				e.skipped[k] = struct{}{}
			} else {
				e.copied[k] = struct{}{}
			}
		}
	}
}

func (e *Engine) saveCopyConfig() error { return atomicJSON(e.copyConfigPath(), e.copyCfg) }

// recordCopied appends keys to the ledger; false when they could not be written.
func (e *Engine) recordCopied(keys []fileKey) bool {
	return e.appendLedger("", e.copied, keys)
}

// skipCopies remembers the items of unfinished copy jobs the user takes off the queue, so
// automatic copying does not queue them again. "Copy all" still sends them. Runs with e.mu
// held, before the jobs are removed or cancelled.
func (e *Engine) skipCopies(match func(*Job) bool) {
	var keys []fileKey
	for _, j := range e.state.Jobs {
		if j.Copy && j.State != "completed" && j.State != "cancelled" && match(j) {
			keys = append(keys, copyJobKeys(j)[1:]...) // Without the content key.
		}
	}
	e.appendLedger(skipMark, e.skipped, keys)
}
func (e *Engine) appendLedger(mark string, set map[fileKey]struct{}, keys []fileKey) bool {
	var b []byte
	var added []fileKey
	for _, k := range keys {
		if _, ok := set[k]; ok {
			continue
		}
		added = append(added, k)
		b = append(b, mark...)
		b = append(b, hex.EncodeToString(k[:])...)
		b = append(b, '\n')
	}
	if len(b) == 0 {
		return true
	}
	f, err := os.OpenFile(e.copyLedgerPath(), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return false
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return false
	}
	for _, k := range added {
		set[k] = struct{}{}
	}
	return true
}

// copyJobKeys are what a finished copy job stands for.
func copyJobKeys(j *Job) []fileKey {
	keys := []fileKey{copyKey(j.Account, "content", j.Fingerprint)}
	for _, value := range j.CopyKeys {
		var k fileKey
		if b, err := hex.DecodeString(value); err == nil && len(b) == len(k) {
			copy(k[:], b)
			keys = append(keys, k)
		}
	}
	return keys
}

// retireCopies records finished copy jobs in the ledger and takes them off the queue.
// Runs with e.mu held. A job whose record could not be written stays.
func (e *Engine) retireCopies() error {
	done := map[string]bool{}
	for _, j := range e.state.Jobs {
		if j.Copy && j.State == "completed" && e.recordCopied(copyJobKeys(j)) {
			done[j.ID] = true
		}
	}
	if len(done) == 0 {
		return nil
	}
	return e.removeJobs(func(j *Job) bool { return done[j.ID] })
}

func (e *Engine) copyAccountFor(name string) bool {
	for _, a := range e.copyCfg.Accounts {
		if copyName(a.Email) == name {
			return true
		}
	}
	return false
}

// beginCopy checks a "begin" for a copy account and fills in the job's copy fields.
func (e *Engine) beginCopy(r Request) ([]string, error) {
	if !r.Copy {
		if strings.HasPrefix(r.Account, copyPrefix) {
			return nil, errRequest
		}
		return nil, nil
	}
	if !e.copyAccountFor(r.Account) || r.Asset != "" || r.Quality != "original" ||
		r.CopyKey == nil || r.CopyKey.Asset == "" || !validAsset(r.CopyKey.Asset) || r.Reupload {
		return nil, errRequest
	}
	k := copyKey(r.Account, "asset", copyItemValue(r.CopyKey.Asset, r.CopyKey.Modified))
	return []string{hex.EncodeToString(k[:])}, nil
}

// sealCopy finishes the import of a copy job whose fingerprint is known. It never touches
// other accounts' jobs: the fingerprint includes the account.
func (e *Engine) sealCopy(j *Job) (any, error) {
	absorb := func(id string) (any, error) {
		j.State = "cancelled"
		if err := e.save(); err != nil {
			return nil, err
		}
		_ = os.RemoveAll(e.jobDir(j.ID))
		return map[string]any{"id": id, "duplicate": true}, nil
	}
	if _, ok := e.copied[copyKey(j.Account, "content", j.Fingerprint)]; ok {
		// Copied before under another identifier or modification time.
		e.recordCopied(copyJobKeys(j))
		return absorb(j.ID)
	}
	for _, old := range e.state.Jobs {
		if old.ID == j.ID || !old.Copy || old.Fingerprint != j.Fingerprint || old.State == "cancelled" {
			continue
		}
		if old.State == "failed" {
			// This import replaces the failed attempt.
			old.State, old.Error = "cancelled", "superseded"
			_ = os.RemoveAll(e.jobDir(old.ID))
			continue
		}
		for _, k := range j.CopyKeys {
			if len(old.CopyKeys) < maxCopyKeys {
				old.CopyKeys = appendUnique(old.CopyKeys, k)
			}
		}
		return absorb(old.ID)
	}
	j.State = "pending"
	if err := e.save(); err != nil {
		return nil, err
	}
	return map[string]any{"id": j.ID}, nil
}

func (e *Engine) copyList() map[string]any {
	accounts := []map[string]any{}
	for _, a := range e.copyCfg.Accounts {
		waiting, failed := 0, 0
		for _, j := range e.state.Jobs {
			if !j.Copy || j.Account != copyName(a.Email) {
				continue
			}
			switch j.State {
			case "pending", "preparing", "uploading", "committing":
				waiting++
			case "failed":
				failed++
			}
		}
		accounts = append(accounts, map[string]any{"email": a.Email, "name": copyName(a.Email), "waiting": waiting, "failed": failed})
	}
	return map[string]any{"accounts": accounts, "auto": e.copyCfg.Auto, "since": e.copyCfg.Since}
}

// copyStates answers, for each item, one letter per copy account in copy_list order:
// "c" copied, "q" waiting or uploading, "f" failed (in Problems) or removed from the queue
// by the user (only "Copy all" sends those again), "." not copied.
func (e *Engine) copyStates(items []CopyItem) (any, error) {
	if len(items) == 0 || len(items) > CopyStatesMax {
		return nil, errRequest
	}
	live := map[fileKey]byte{}
	for _, j := range e.state.Jobs {
		if !j.Copy {
			continue
		}
		var state byte
		switch j.State {
		case "pending", "preparing", "uploading", "committing":
			state = 'q'
		case "failed":
			state = 'f'
		case "completed":
			state = 'c'
		default:
			continue
		}
		for _, value := range j.CopyKeys {
			var k fileKey
			if b, err := hex.DecodeString(value); err == nil && len(b) == len(k) {
				copy(k[:], b)
				if live[k] == 0 || state == 'q' || state == 'c' {
					live[k] = state
				}
			}
		}
	}
	states := make([]string, len(items))
	for i, item := range items {
		if item.Asset == "" || !validAsset(item.Asset) {
			return nil, errRequest
		}
		value := copyItemValue(item.Asset, item.Modified)
		line := make([]byte, len(e.copyCfg.Accounts))
		for a, account := range e.copyCfg.Accounts {
			k := copyKey(copyName(account.Email), "asset", value)
			line[a] = '.'
			if _, ok := e.copied[k]; ok {
				line[a] = 'c'
			} else if live[k] != 0 {
				line[a] = live[k]
			} else if _, ok := e.skipped[k]; ok {
				line[a] = 'f'
			}
		}
		states[i] = string(line)
	}
	return map[string]any{"states": states}, nil
}

// copyAdd signs a copy account in (network; without e.mu) and saves it.
func (e *Engine) copyAdd(r Request) (any, error) {
	if len(r.Secret) == 0 || len(r.Secret) > 8192 {
		return nil, errRequest
	}
	e.mu.Lock()
	unavailable := e.stopped || e.fault || e.nativeRelay != nil
	e.mu.Unlock()
	if unavailable {
		return nil, errRequest
	}
	email, credential, err := copyExchange(r.Secret)
	if err != nil {
		return nil, errors.New("sign-in failed")
	}
	if email == "" || len(email) > 320 || strings.ContainsAny(email, "\r\n\x00 ") {
		return nil, errRequest
	}
	// The account Google Photos backs up to cannot also receive copies.
	if strings.EqualFold(email, selectedAccount()) {
		return nil, errCopySelf
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopped {
		return nil, errors.New("engine stopped")
	}
	if s := e.copyCfg.Source; s != nil && strings.EqualFold(s.Email, email) {
		return nil, errCopySource
	}
	next := e.copyCfg
	next.Accounts = append([]copyAccount(nil), e.copyCfg.Accounts...)
	found := false
	for i := range next.Accounts {
		if strings.EqualFold(next.Accounts[i].Email, email) {
			next.Accounts[i] = copyAccount{email, credential}
			found = true
		}
	}
	if !found {
		if len(next.Accounts) >= maxCopyAccts {
			return nil, errRequest
		}
		next.Accounts = append(next.Accounts, copyAccount{email, credential})
	}
	previous := e.copyCfg
	e.copyCfg = next
	if err := e.saveCopyConfig(); err != nil {
		e.copyCfg = previous
		return nil, err
	}
	backend.GunshotSetCopyCredential(copyName(email), credential)
	// Signed in again: what failed with the old sign-in is tried again, and automatic
	// copying is no longer held back by those failures.
	retried := false
	for _, j := range e.state.Jobs {
		if j.Copy && j.Account == copyName(email) && j.State == "failed" && j.Error == "upload_failed_check_account_and_network" {
			j.resetRetry()
			retried = true
		}
	}
	if retried {
		if err := e.save(); err != nil {
			return nil, err
		}
	}
	return map[string]any{"email": email}, nil
}

// cancelCopies drops copy jobs that are not finished, for one account or all ("").
func (e *Engine) cancelCopies(name string) error {
	match := func(j *Job) bool {
		return j.Copy && (name == "" || j.Account == name) && j.State != "completed"
	}
	for _, j := range e.state.Jobs {
		if match(j) {
			if cancel := e.active[j.ID]; cancel != nil {
				cancel()
			}
		}
	}
	return e.removeJobs(match)
}

func (e *Engine) copyRemove(email string) (any, error) {
	name := copyName(email)
	if !e.copyAccountFor(name) {
		return nil, errRequest
	}
	e.lib.mu.Lock()
	copyingThere := slices.ContainsFunc(e.lib.targets, func(t string) bool { return copyName(t) == name })
	e.lib.mu.Unlock()
	if copyingThere {
		e.stopLibrary()
	}
	if err := e.cancelCopies(name); err != nil {
		return nil, err
	}
	next := e.copyCfg
	next.Accounts = []copyAccount{}
	for _, a := range e.copyCfg.Accounts {
		if copyName(a.Email) != name {
			next.Accounts = append(next.Accounts, a)
		}
	}
	if len(next.Accounts) == 0 {
		next.Auto = false
	}
	previous := e.copyCfg
	e.copyCfg = next
	if err := e.saveCopyConfig(); err != nil {
		e.copyCfg = previous
		return nil, err
	}
	backend.GunshotSetCopyCredential(name, "")
	return nil, nil
}

// copySettings turns automatic copying on (from now: since) or off.
func (e *Engine) copySettings(auto bool, since int64) (any, error) {
	if auto && (len(e.copyCfg.Accounts) == 0 || since <= 0) {
		return nil, errRequest
	}
	previous := e.copyCfg
	if auto && !e.copyCfg.Auto {
		e.copyCfg.Since = since
	}
	e.copyCfg.Auto = auto
	if err := e.saveCopyConfig(); err != nil {
		e.copyCfg = previous
		return nil, err
	}
	return nil, nil
}
