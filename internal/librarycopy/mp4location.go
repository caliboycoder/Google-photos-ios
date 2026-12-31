package librarycopy

// Writing a location into an MP4 or MOV without ExifTool (the app): a "©xyz" entry, the
// one Android cameras and Google Photos use, is added to the file's metadata. Picture and
// sound are copied unchanged; only the tables that point at them move with them.

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
)

const maxMetadata = 256 << 20

var errUnsupportedVideo = errors.New("this kind of video file cannot take a location")

type atom struct {
	kind   string
	offset int64 // Of its header.
	header int64
	size   int64 // With the header.
}

// atomsIn lists the boxes of b.
func atomsIn(b []byte) ([]atom, error) {
	var atoms []atom
	for offset := int64(0); offset < int64(len(b)); {
		rest := b[offset:]
		if len(rest) < 8 {
			if len(rest) == 4 && binary.BigEndian.Uint32(rest) == 0 {
				break // QuickTime ends some lists with four zero bytes.
			}
			return nil, errUnsupportedVideo
		}
		a := atom{kind: string(rest[4:8]), offset: offset, header: 8, size: int64(binary.BigEndian.Uint32(rest))}
		switch a.size {
		case 0:
			a.size = int64(len(rest))
		case 1:
			if len(rest) < 16 {
				return nil, errUnsupportedVideo
			}
			a.header, a.size = 16, int64(binary.BigEndian.Uint64(rest[8:]))
		}
		if a.size < a.header || a.size > int64(len(rest)) {
			return nil, errUnsupportedVideo
		}
		atoms = append(atoms, a)
		offset += a.size
	}
	return atoms, nil
}

// topAtoms reads the file's top-level boxes without reading their contents.
func topAtoms(f *os.File, size int64) ([]atom, error) {
	var atoms []atom
	head := make([]byte, 16)
	for offset := int64(0); offset < size; {
		n, err := f.ReadAt(head, offset)
		if n < 8 {
			if err != nil && err != io.EOF {
				return nil, err
			}
			return nil, errUnsupportedVideo
		}
		a := atom{kind: string(head[4:8]), offset: offset, header: 8, size: int64(binary.BigEndian.Uint32(head))}
		switch a.size {
		case 0:
			a.size = size - offset
		case 1:
			if n < 16 {
				return nil, errUnsupportedVideo
			}
			a.header, a.size = 16, int64(binary.BigEndian.Uint64(head[8:]))
		}
		if a.size < a.header || a.size > size-offset {
			return nil, errUnsupportedVideo
		}
		atoms = append(atoms, a)
		offset += a.size
	}
	return atoms, nil
}

func box(kind string, body []byte) []byte {
	out := binary.BigEndian.AppendUint32(make([]byte, 0, len(body)+8), uint32(len(body)+8))
	return append(append(out, kind...), body...)
}

// shiftOffsets moves, in the sample tables of moov's body, every file position at or
// after from by delta.
func shiftOffsets(b []byte, from, delta int64, depth int) error {
	atoms, err := atomsIn(b)
	if err != nil {
		return err
	}
	for _, a := range atoms {
		body := b[a.offset+a.header : a.offset+a.size]
		switch a.kind {
		case "trak", "mdia", "minf", "stbl":
			if depth < 6 {
				if err := shiftOffsets(body, from, delta, depth+1); err != nil {
					return err
				}
			}
		case "stco", "co64", "saio":
			if len(body) < 8 {
				return errUnsupportedVideo
			}
			width, at := 4, 4
			if a.kind == "co64" || (a.kind == "saio" && body[0] == 1) {
				width = 8
			}
			if a.kind == "saio" && body[3]&1 != 0 {
				at += 8
			}
			if len(body) < at+4 {
				return errUnsupportedVideo
			}
			count := int(binary.BigEndian.Uint32(body[at:]))
			at += 4
			if count < 0 || count > (len(body)-at)/width {
				return errUnsupportedVideo
			}
			for i := range count {
				entry := body[at+i*width:]
				if width == 8 {
					if v := int64(binary.BigEndian.Uint64(entry)); v >= from {
						binary.BigEndian.PutUint64(entry, uint64(v+delta))
					}
					continue
				}
				if v := int64(binary.BigEndian.Uint32(entry)); v >= from {
					if v+delta > math.MaxUint32 {
						return errUnsupportedVideo
					}
					binary.BigEndian.PutUint32(entry, uint32(v+delta))
				}
			}
		}
	}
	return nil
}

// appleLocation is the same location as a "meta" key list, which Apple's software reads in
// MP4 files too.
func appleLocation(text string) []byte {
	const key = "com.apple.quicktime.location.ISO6709"
	handler := append(make([]byte, 8), "mdta"...)
	handler = append(handler, make([]byte, 13)...)
	keys := binary.BigEndian.AppendUint32(make([]byte, 4), 1) // Version and flags, one key.
	keys = binary.BigEndian.AppendUint32(keys, uint32(8+len(key)))
	keys = append(append(keys, "mdta"...), key...)
	// Type 1: UTF-8 text; the locale is left empty.
	data := append(binary.BigEndian.AppendUint64(nil, 1<<32), text...)
	list := box("\x00\x00\x00\x01", box("data", data)) // The item of key 1.
	return box("meta", slices.Concat(box("hdlr", handler), box("keys", keys), box("ilst", list)))
}

// locatedMoov returns moov's body with the location added, or nil when it has one.
func locatedMoov(moov []byte, latitude, longitude float64) ([]byte, error) {
	atoms, err := atomsIn(moov)
	if err != nil {
		return nil, err
	}
	// Apple's cameras name the location in a key list instead.
	if bytes.Contains(moov, []byte("com.apple.quicktime.location.ISO6709")) {
		return nil, nil
	}
	text := fmt.Sprintf("%+08.4f%+09.4f/", latitude, longitude)
	value := binary.BigEndian.AppendUint16(nil, uint16(len(text)))
	value = append(binary.BigEndian.AppendUint16(value, 0x15c7), text...) // Language: undetermined.
	entry := box("\xa9xyz", value)
	var out []byte
	added, hasMeta := false, false
	for _, a := range atoms {
		hasMeta = hasMeta || a.kind == "meta"
		whole := moov[a.offset : a.offset+a.size]
		switch a.kind {
		case "mvex", "iloc", "cmov": // cmov: the tables are compressed.
			return nil, errUnsupportedVideo
		case "udta":
			if added {
				break
			}
			body := whole[a.header:]
			children, err := atomsIn(body)
			if err != nil {
				return nil, err
			}
			end := int64(0)
			for _, c := range children {
				if c.kind == "\xa9xyz" || c.kind == "loci" {
					return nil, nil
				}
				end = c.offset + c.size
			}
			whole = box("udta", slices.Concat(body[:end], entry, body[end:]))
			added = true
		}
		out = append(out, whole...)
	}
	if !added {
		out = append(out, box("udta", entry)...)
	}
	// A file with a key list of its own keeps just the one entry.
	if !hasMeta {
		out = append(out, appleLocation(text)...)
	}
	return out, nil
}

// AddLocationMP4 writes the coordinates into an MP4 or MOV that has none. It reports
// whether the file was changed; a file it does not understand is left as it was.
func AddLocationMP4(ctx context.Context, path string, latitude, longitude float64) (bool, error) {
	if !(latitude >= -90 && latitude <= 90 && longitude >= -180 && longitude <= 180) {
		return false, errors.New("coordinates out of range")
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	atoms, err := topAtoms(f, info.Size())
	if err != nil {
		return false, err
	}
	index := -1
	for i, a := range atoms {
		switch a.kind {
		case "moov":
			if index >= 0 {
				return false, errUnsupportedVideo
			}
			index = i
		case "moof", "meta": // Fragments and item tables hold positions of their own.
			return false, errUnsupportedVideo
		}
	}
	if index < 0 || atoms[index].size > maxMetadata {
		return false, errUnsupportedVideo
	}
	moov := atoms[index]
	old := make([]byte, moov.size)
	if _, err := f.ReadAt(old, moov.offset); err != nil {
		return false, err
	}
	body, err := locatedMoov(old[moov.header:], latitude, longitude)
	if err != nil || body == nil {
		return false, err
	}
	if int64(len(body))+8 > math.MaxUint32 {
		return false, errUnsupportedVideo
	}
	// Whatever follows moov moves; so do the positions that point there.
	end := moov.offset + moov.size
	if err := shiftOffsets(body, end, int64(len(body))+8-moov.size, 0); err != nil {
		return false, err
	}
	temporary := path + ".located"
	out, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return false, err
	}
	defer os.Remove(temporary)
	for _, part := range []io.Reader{io.NewSectionReader(f, 0, moov.offset), bytes.NewReader(box("moov", body)),
		io.NewSectionReader(f, end, info.Size()-end)} {
		if err = ctx.Err(); err != nil {
			break
		}
		if _, err = io.Copy(out, part); err != nil {
			break
		}
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return false, err
	}
	if err := os.Rename(temporary, path); err != nil {
		return false, err
	}
	return true, nil
}
