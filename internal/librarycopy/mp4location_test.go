package librarycopy

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// video builds a file whose single chunk is "video data", with moov before or after it.
func video(moovFirst bool, extra ...[]byte) []byte {
	ftyp := box("ftyp", []byte("mp42\x00\x00\x00\x00mp42"))
	mdat := box("mdat", []byte("video data"))
	moov := func(offset int) []byte {
		stco := binary.BigEndian.AppendUint32([]byte{0, 0, 0, 0, 0, 0, 0, 1}, uint32(offset))
		parts := box("trak", box("mdia", box("minf", box("stbl", box("stco", stco)))))
		for _, e := range extra {
			parts = append(parts, e...)
		}
		return box("moov", parts)
	}
	var file []byte
	if moovFirst {
		offset := len(ftyp) + len(moov(0)) + 8
		file = append(append(append(file, ftyp...), moov(offset)...), mdat...)
	} else {
		file = append(append(append(file, ftyp...), mdat...), moov(len(ftyp)+8)...)
	}
	return file
}

func chunk(b []byte) string {
	i := bytes.Index(b, []byte("stco"))
	offset := binary.BigEndian.Uint32(b[i+12:])
	return string(b[offset : offset+10])
}

func TestAddLocationMP4(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v.mp4")
	write := func(b []byte) {
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	add := func() (bool, []byte, error) {
		changed, err := AddLocationMP4(context.Background(), path, 12.9, -77.5)
		b, _ := os.ReadFile(path)
		return changed, b, err
	}
	udta := box("udta", append(box("name", []byte("x")), 0, 0, 0, 0))
	for _, file := range [][]byte{video(true), video(false), video(true, udta), video(false, udta)} {
		write(file)
		changed, out, err := add()
		if err != nil || !changed || chunk(out) != "video data" || !bytes.Contains(out, []byte("\xa9xyz\x00\x12\x15\xc7+12.9000-077.5000/")) {
			t.Fatalf("%v %v %q", changed, err, out)
		}
		// Once: the file now has a location.
		if changed, again, err := add(); err != nil || changed || !bytes.Equal(again, out) {
			t.Fatalf("added twice: %v %v", changed, err)
		}
	}
	// Files that have a location, or are not understood, stay as they were.
	for name, file := range map[string][]byte{
		"apple":      video(true, box("meta", []byte("com.apple.quicktime.location.ISO6709"))),
		"3gpp":       video(true, box("udta", box("loci", []byte("x")))),
		"fragmented": append(video(true), box("moof", nil)...),
		"compressed": video(true, box("cmov", []byte("x"))),
		"not video":  []byte("\xff\xd8\xff photo"),
		"truncated":  video(true)[:40],
	} {
		write(file)
		if changed, out, _ := add(); changed || !bytes.Equal(out, file) {
			t.Fatalf("%s was changed", name)
		}
	}
	if _, err := AddLocationMP4(context.Background(), path, 91, 0); err == nil {
		t.Fatal("bad coordinates accepted")
	}
}
