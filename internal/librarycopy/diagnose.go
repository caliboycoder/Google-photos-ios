package librarycopy

// A report on items that keep failing: what the source lists for them now and what each
// download address returns, with which fingerprint it agrees. It only reads.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	backend "app/backend"
)

const (
	diagnoseKeys  = 3
	diagnoseLinks = 6
	diagnoseLimit = 100 << 20
)

// Diagnose writes the report for items to w. work is a folder for the test downloads.
func Diagnose(ctx context.Context, source Source, items []Item, work string, w io.Writer, progress func(string)) error {
	if err := os.MkdirAll(work, 0700); err != nil {
		return err
	}
	defer os.RemoveAll(work)
	progress("Reading the current photo list…")
	wanted := map[string]bool{}
	for _, item := range items {
		for _, key := range item.MediaKeys {
			wanted[key] = true
		}
	}
	now := map[string]backend.GunshotLibraryItem{}
	if err := source.List(ctx, func(e backend.GunshotLibraryItem) {
		if wanted[e.MediaKey] {
			now[e.MediaKey] = e
		}
	}); err != nil {
		return err
	}
	c := &Copier{Source: source}
	for n, item := range items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		progress(fmt.Sprintf("Checking %d of %d: %s", n+1, len(items), item.Name))
		fmt.Fprintf(w, "\n%s: %d bytes listed, video %t, Live Photo %t, %d entries\n", item.Name, item.Size, item.Video, item.Motion, len(item.MediaKeys))
		for i, key := range item.MediaKeys[:min(len(item.MediaKeys), diagnoseKeys)] {
			entry, listed := now[key]
			if !listed {
				fmt.Fprintf(w, " entry %d: no longer in the library\n", i+1)
			} else {
				fmt.Fprintf(w, " entry %d: %d bytes, origin %d, trashed %t, original quality %t; fingerprints %s\n",
					i+1, entry.Size, entry.Origin, entry.Trashed, entry.Original, agreement(entry.Hashes))
			}
			links, err := source.DownloadLinks(ctx, key)
			if err != nil {
				fmt.Fprintf(w, "  no download addresses: %v\n", err)
				continue
			}
			for _, link := range links[:min(len(links), diagnoseLinks)] {
				path := filepath.Join(work, "file")
				size, sum, err := c.save(ctx, link.URL, path, diagnoseLimit)
				if err != nil {
					fmt.Fprintf(w, "  %s: %v\n", link.Field, err)
					continue
				}
				var matches []string
				for _, name := range []string{"first", "second", "key"} {
					if bytes.Equal(entry.Hashes[name], sum) {
						matches = append(matches, name)
					}
				}
				google := "not known"
				switch found, err := source.FindByHash(sum); {
				case err != nil:
					google = "lookup failed"
				case found == key:
					google = "this entry"
				case slices.Contains(item.MediaKeys, found):
					google = "another entry of this file"
				case found != "":
					google = "another file"
				}
				fmt.Fprintf(w, "  %s: %d bytes %s; listed fingerprint %s; Google: %s\n",
					link.Field, size, strings.TrimPrefix(extensionOf(path), "."), strings.Join(matches, "+"), google)
			}
		}
	}
	return nil
}

// agreement says which of a listing's fingerprints are equal.
func agreement(hashes map[string][]byte) string {
	var parts []string
	for _, pair := range [][2]string{{"first", "second"}, {"first", "key"}} {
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
