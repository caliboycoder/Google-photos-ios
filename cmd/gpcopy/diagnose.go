package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/tqmane/gunshot/internal/librarycopy"
)

const diagnoseMost = 15

// failingItems are the not yet copied items whose last failure was not Google's download
// limit, as failures.txt records them.
func (t *tool) failingItems(library *librarycopy.Library) ([]librarycopy.Item, error) {
	f, err := os.Open(t.path("failures.txt"))
	if err != nil {
		return nil, errors.New("no failures are recorded")
	}
	defer f.Close()
	// Lines are: time, name, "taken <day>", reason. A name can stand for several files.
	reasons := map[string]string{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		if fields := strings.Split(scanner.Text(), "\t"); len(fields) == 4 {
			reasons[fields[1]+"\t"+fields[2]] = fields[3]
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	var ledgers []*librarycopy.Ledger
	for _, email := range t.accounts.Targets {
		done, err := t.ledger(email)
		if err != nil {
			return nil, err
		}
		ledgers = append(ledgers, done)
	}
	var items []librarycopy.Item
	for _, item := range library.Items {
		reason, failed := reasons[item.Name+"\ttaken "+time.UnixMilli(item.Taken).Format("2006-01-02")]
		if !failed || strings.Contains(reason, "429") {
			continue
		}
		for _, done := range ledgers {
			if !done.Has(item.ID) {
				items = append(items, item)
				break
			}
		}
		if len(items) == diagnoseMost {
			break
		}
	}
	return items, nil
}

func (t *tool) diagnose() error {
	library, err := t.library()
	if err != nil {
		return err
	}
	items, err := t.failingItems(library)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		fmt.Println("No files are failing for reasons other than Google's download limit.")
		return nil
	}
	source, err := t.source()
	if err != nil {
		return err
	}
	report, err := os.OpenFile(t.path("diagnosis.txt"), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer report.Close()
	ctx, stop := interruptible()
	defer stop()
	fmt.Fprintf(report, "Pixel copy check of %d files, %s\n", len(items), time.Now().Format("2006-01-02 15:04"))
	if err := librarycopy.Diagnose(ctx, source, items, t.path("work-check"), report, func(line string) { fmt.Println(" ", line) }); err != nil {
		return err
	}
	fmt.Println("The report is in", t.path("diagnosis.txt"))
	return nil
}
