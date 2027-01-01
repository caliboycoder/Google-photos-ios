// Command gpcopy copies one Google Photos library to other accounts from a Mac, through
// the same Pixel profile the app uses. Start it with scripts/mac-copy.sh.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	backend "app/backend"

	"github.com/tqmane/gunshot/internal/librarycopy"
)

const keychainService = "dev.revancedphotos.gpcopy"

type accounts struct {
	Source  string   `json:"source"`
	Targets []string `json:"targets"`
}

type tool struct {
	dir      string
	accounts accounts
	in       *bufio.Scanner
}

func main() {
	config, err := os.UserConfigDir()
	if err != nil {
		fail(err)
	}
	t := &tool{dir: filepath.Join(config, "gpcopy"), in: bufio.NewScanner(os.Stdin)}
	if err := os.MkdirAll(t.dir, 0700); err != nil {
		fail(err)
	}
	if b, err := os.ReadFile(t.path("accounts.json")); err == nil {
		if err := json.Unmarshal(b, &t.accounts); err != nil {
			fail(errors.New("accounts.json is damaged: " + t.path("accounts.json")))
		}
	}
	t.menu()
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

func (t *tool) path(name string) string {
	return filepath.Join(t.dir, strings.ReplaceAll(name, "/", "_"))
}

func (t *tool) save() error {
	b, err := json.MarshalIndent(t.accounts, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(t.path("accounts.json"), b, 0600)
}

// ask prints a question and returns the answer; end of input quits.
func (t *tool) ask(question string) string {
	fmt.Print(question)
	if !t.in.Scan() {
		fmt.Println()
		os.Exit(0)
	}
	return strings.TrimSpace(t.in.Text())
}

func (t *tool) menu() {
	for {
		source := t.accounts.Source
		if source == "" {
			source = "not signed in"
		}
		targets := strings.Join(t.accounts.Targets, ", ")
		if targets == "" {
			targets = "none yet"
		}
		fmt.Printf("\nPixel copy\n  Copy from: %s\n  Copy to:   %s\n\n", source, targets)
		fmt.Print("  1  Sign in to the account that has the photos\n  2  Add an account to copy to\n" +
			"  3  Remove an account\n  4  Read the photo list of the source account\n  5  Copy photos\n" +
			"  6  Show progress\n  7  Check the files that keep failing (writes a report)\n  q  Quit\n\n")
		var err error
		switch t.ask("Choose: ") {
		case "1":
			err = t.signIn(true)
		case "2":
			err = t.signIn(false)
		case "3":
			err = t.remove()
		case "4":
			_, err = t.scan()
		case "5":
			err = t.copy()
		case "6":
			err = t.status()
		case "7":
			err = t.diagnose()
		case "q", "Q":
			return
		}
		if err != nil {
			fmt.Println("Error:", err)
		}
	}
}

// signIn opens Google's sign-in window and keeps the sign-in in the Mac's keychain.
func (t *tool) signIn(asSource bool) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	fmt.Println("A sign-in window opens. Sign in there and accept the terms.")
	cmd := exec.Command(filepath.Join(filepath.Dir(self), "gpcopy-signin"))
	cmd.Stderr = os.Stderr
	token, err := cmd.Output()
	if err != nil || len(strings.TrimSpace(string(token))) == 0 {
		return errors.New("sign-in was not finished")
	}
	fmt.Println("Checking the sign-in…")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	email, credential, err := backend.GunshotExchangeCopyAccount(ctx, strings.TrimSpace(string(token)))
	if err != nil {
		return errors.New("Google did not accept the sign-in")
	}
	email = strings.ToLower(email)
	isTarget := slices.Contains(t.accounts.Targets, email)
	if asSource && isTarget {
		return fmt.Errorf("%s receives copies; remove it there first", email)
	}
	if !asSource && email == t.accounts.Source {
		return fmt.Errorf("%s is the account the photos come from", email)
	}
	if err := storeCredential(email, credential); err != nil {
		return err
	}
	switch {
	case asSource:
		t.accounts.Source = email
	case !isTarget:
		t.accounts.Targets = append(t.accounts.Targets, email)
	}
	fmt.Println("Signed in:", email)
	return t.save()
}

func (t *tool) remove() error {
	all := append([]string(nil), t.accounts.Targets...)
	if t.accounts.Source != "" {
		all = append(all, t.accounts.Source)
	}
	if len(all) == 0 {
		return nil
	}
	for i, email := range all {
		fmt.Printf("  %d  %s\n", i+1, email)
	}
	n, err := strconv.Atoi(t.ask("Remove which number (Enter to cancel): "))
	if err != nil || n < 1 || n > len(all) {
		return nil
	}
	email := all[n-1]
	deleteCredential(email)
	if email == t.accounts.Source {
		t.accounts.Source = ""
	}
	t.accounts.Targets = slices.DeleteFunc(t.accounts.Targets, func(s string) bool { return s == email })
	fmt.Println("Removed the sign-in for", email, "(its photos are untouched).")
	return t.save()
}

func (t *tool) source() (*backend.GunshotLibrary, error) {
	if t.accounts.Source == "" {
		return nil, errors.New("sign in to the source account first (1)")
	}
	credential, err := loadCredential(t.accounts.Source)
	if err != nil {
		return nil, err
	}
	return backend.GunshotOpenLibrary(credential)
}

func (t *tool) libraryPath() string { return t.path("library-" + t.accounts.Source + ".json") }

func (t *tool) scan() (*librarycopy.Library, error) {
	source, err := t.source()
	if err != nil {
		return nil, err
	}
	ctx, stop := interruptible()
	defer stop()
	fmt.Println("Reading the photo list. Ctrl-C stops.")
	last := time.Now()
	library, err := librarycopy.Scan(ctx, source, t.accounts.Source, func(listed int) {
		if time.Since(last) > 300*time.Millisecond {
			last = time.Now()
			fmt.Printf("\r  %d entries so far", listed)
		}
	})
	fmt.Println()
	if err != nil {
		return nil, err
	}
	if err := library.Save(t.libraryPath()); err != nil {
		return nil, err
	}
	describe(library)
	return library, nil
}

func describe(library *librarycopy.Library) {
	photos, videos, live, archived, size := library.Totals()
	fmt.Printf("\nPhoto list read %s:\n", library.Scanned.Format("2006-01-02 15:04"))
	fmt.Printf("  Unique files:    %d (photos %d, Live Photos %d, videos %d), %s\n",
		len(library.Items), photos, live, videos, gigabytes(size))
	fmt.Printf("  Of them archived (hidden from the Photos page): %d\n", archived)
	// A second way of counting, to compare with the number Google Photos shows.
	shots := map[string]bool{}
	for _, item := range library.Items {
		shots[fmt.Sprintf("%s@%d", strings.ToLower(item.Name), item.Taken)] = true
	}
	fmt.Printf("  Distinct by file name and time taken: %d\n", len(shots))
	fmt.Printf("  Google listed %d entries; %d are repeats of the same file and %d are in the trash.\n",
		library.Listed, library.Listed-library.Trashed-len(library.Items), library.Trashed)
}

func (t *tool) library() (*librarycopy.Library, error) {
	if t.accounts.Source == "" {
		return nil, errors.New("sign in to the source account first (1)")
	}
	library, err := librarycopy.LoadLibrary(t.libraryPath())
	if err == nil {
		return library, nil
	}
	return t.scan()
}

// chooseTargets asks which accounts this run copies to.
func (t *tool) chooseTargets() ([]string, error) {
	if len(t.accounts.Targets) == 0 {
		return nil, errors.New("add an account to copy to first (2)")
	}
	if len(t.accounts.Targets) == 1 {
		return t.accounts.Targets, nil
	}
	for i, email := range t.accounts.Targets {
		fmt.Printf("  %d  %s\n", i+1, email)
	}
	answer := t.ask("Copy to which accounts? Numbers separated by commas, Enter for all: ")
	if answer == "" {
		return t.accounts.Targets, nil
	}
	var chosen []string
	for _, part := range strings.Split(answer, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n < 1 || n > len(t.accounts.Targets) {
			return nil, fmt.Errorf("%q is not one of the numbers", part)
		}
		if !slices.Contains(chosen, t.accounts.Targets[n-1]) {
			chosen = append(chosen, t.accounts.Targets[n-1])
		}
	}
	return chosen, nil
}

func (t *tool) ledger(email string) (*librarycopy.Ledger, error) {
	return librarycopy.OpenLedger(t.path("done-" + email + ".txt"))
}

func (t *tool) copy() error {
	library, err := t.library()
	if err != nil {
		return err
	}
	chosen, err := t.chooseTargets()
	if err != nil {
		return err
	}
	source, err := t.source()
	if err != nil {
		return err
	}
	copier := &librarycopy.Copier{Source: source, Work: t.path("work"), Parallel: 3, Location: librarycopy.AddLocation,
		FreeSpace: func() (int64, error) {
			var st syscall.Statfs_t
			if err := syscall.Statfs(t.dir, &st); err != nil {
				return 0, err
			}
			return int64(st.Bavail) * int64(st.Bsize), nil
		}}
	for _, email := range chosen {
		credential, err := loadCredential(email)
		if err != nil {
			return err
		}
		session, err := backend.GunshotOpenSession(credential)
		if err != nil {
			return err
		}
		done, err := t.ledger(email)
		if err != nil {
			return err
		}
		copier.Accounts = append(copier.Accounts, librarycopy.Account{Name: email, Target: session, Done: done})
	}
	pending := copier.Pending(library.Items)
	if len(pending) == 0 {
		fmt.Println("Everything in the photo list is already copied to", strings.Join(chosen, ", "))
		return nil
	}
	var size int64
	for _, item := range pending {
		size += item.Size
	}
	fmt.Printf("\n%d files (%s) are not yet on every chosen account.\n", len(pending), gigabytes(size))
	answer := strings.ToLower(t.ask("How many to copy now? A number, or all (Enter to cancel): "))
	count := len(pending)
	if answer != "all" {
		if count, err = strconv.Atoi(answer); err != nil || count <= 0 {
			return nil
		}
		count = min(count, len(pending))
	}
	if strings.HasPrefix(strings.ToLower(t.ask("Oldest first or newest first? [O/n] ")), "n") {
		slices.Reverse(pending)
	}
	failedBefore, err := librarycopy.OpenLedger(t.path("failed-" + t.accounts.Source + ".txt"))
	if err != nil {
		return err
	}
	librarycopy.FailedLast(pending, failedBefore)
	copier.FailedBefore = failedBefore.Has
	pending = pending[:count]
	size = 0
	for _, item := range pending {
		size += item.Size
	}
	fmt.Printf("\nThis downloads up to %s and uploads up to %s to %s.\n",
		gigabytes(size), gigabytes(size*int64(len(chosen))), strings.Join(chosen, ", "))
	if !strings.HasPrefix(strings.ToLower(t.ask("Start? [y/N] ")), "y") {
		return nil
	}
	ctx, stop := interruptible()
	defer stop()
	// The Mac does not sleep while this runs.
	awake := exec.Command("caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	if awake.Start() == nil {
		defer func() { _ = awake.Process.Kill(); _ = awake.Wait() }()
	}
	fmt.Println("Copying. Ctrl-C stops; what is finished is not copied again.")
	started := time.Now()
	var finished, failed, copied, had, unconfirmed int
	var bytes int64
	copier.Report = func(r librarycopy.Result) {
		finished++
		bytes += r.Bytes
		var what []string
		if len(r.Copied) > 0 {
			copied++
			what = append(what, "copied to "+strings.Join(r.Copied, ", "))
		}
		if len(r.Had) > 0 {
			what = append(what, "already on "+strings.Join(r.Had, ", "))
			if len(r.Copied) == 0 {
				had++
			}
		}
		if r.Note != "" {
			what = append(what, r.Note)
		}
		if r.Unconfirmed && len(r.Copied) > 0 {
			unconfirmed++
			what = append(what, "size matches, Google's fingerprint does not")
			t.note("unconfirmed.txt", r.Item, "copied with the listed size; content not confirmed")
		}
		if r.Err != nil {
			failed++
			what = append(what, "FAILED: "+r.Err.Error())
			t.logFailure(r)
			_ = failedBefore.Add(r.Item.ID)
		}
		fmt.Printf("[%d/%d] %s %s · %s\n", finished, count, r.Item.Name, megabytes(r.Item.Size), strings.Join(what, " · "))
		if finished%50 == 0 {
			left := time.Since(started) / time.Duration(finished) * time.Duration(count-finished)
			fmt.Printf("  %s downloaded, about %s left\n", gigabytes(bytes), left.Round(time.Minute))
		}
	}
	copier.Limit = func(kind string, until time.Time) {
		if until.IsZero() {
			fmt.Printf("  Google allows %s downloads again.\n", kind)
			return
		}
		fmt.Printf("  Google is limiting %s downloads. They wait until %s and then are tried again; other files go on.\n",
			kind, until.Format("15:04"))
	}
	err = copier.Run(ctx, pending)
	fmt.Printf("\n%d copied, %d already there, %d failed, %d not tried. %s downloaded in %s.\n",
		copied, had, failed, count-finished, gigabytes(bytes), time.Since(started).Round(time.Second))
	if unconfirmed > 0 {
		fmt.Printf("%d copied files could only be checked by size. They are listed in %s; please look at them.\n", unconfirmed, t.path("unconfirmed.txt"))
	}
	if failed > 0 {
		fmt.Println("Failures are listed in", t.path("failures.txt"), "and are tried again next time.")
	}
	var later *librarycopy.LimitedError
	if errors.As(err, &later) {
		fmt.Printf("Google is still limiting downloads, so %d files are left. Run 5 again in some hours.\n", later.Left)
		return nil
	}
	if errors.Is(err, context.Canceled) {
		fmt.Println("Stopped.")
		return nil
	}
	return err
}

func (t *tool) logFailure(r librarycopy.Result) {
	t.note("failures.txt", r.Item, r.Err.Error())
}

// note appends a line about an item to a log file.
func (t *tool) note(file string, item librarycopy.Item, text string) {
	f, err := os.OpenFile(t.path(file), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s\t%s\ttaken %s\t%s\n", time.Now().Format("2006-01-02 15:04"), item.Name,
		time.UnixMilli(item.Taken).Format("2006-01-02"), strings.ReplaceAll(text, "\n", " "))
}

func (t *tool) status() error {
	library, err := t.library()
	if err != nil {
		return err
	}
	describe(library)
	fmt.Println()
	for _, email := range t.accounts.Targets {
		done, err := t.ledger(email)
		if err != nil {
			return err
		}
		n := 0
		for _, item := range library.Items {
			if done.Has(item.ID) {
				n++
			}
		}
		fmt.Printf("  %s: %d of %d copied, %d left\n", email, n, len(library.Items), len(library.Items)-n)
	}
	return nil
}

// interruptible is a context Ctrl-C ends; a second Ctrl-C quits at once.
func interruptible() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}

func gigabytes(n int64) string { return fmt.Sprintf("%.2f GB", float64(n)/1e9) }

func megabytes(n int64) string { return fmt.Sprintf("%.1f MB", float64(n)/1e6) }
