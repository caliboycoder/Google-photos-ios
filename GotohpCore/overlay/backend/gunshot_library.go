package backend

// Reading an account's library: list its items and download one's original file. Nothing
// here changes the account. The requests and the response fields follow
// xob0t/google_photos_mobile_client (MIT License, Copyright (c) 2024 xob0t).

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

// Variables so that tests can use a local server.
var (
	libraryRetry            = DefaultRetryConfig()
	libraryListEndpoint     = "https://photosdata-pa.googleapis.com/6439526531001121323/18047484249733410717"
	libraryDownloadEndpoint = "https://photosdata-pa.googleapis.com/$rpc/social.frontend.photos.preparedownloaddata.v1.PhotosPrepareDownloadDataService/PhotosPrepareDownload"
	libraryDownloadHosts    = []string{".googleusercontent.com", ".google.com", ".googleapis.com", ".googlevideo.com"}
	libraryDownloadSchemes  = []string{"https"}
)

const (
	libraryMaxPages    = 20000
	libraryMaxResponse = 128 << 20
)

// GunshotLibraryItem is one item of a library listing.
type GunshotLibraryItem struct {
	MediaKey string
	Name     string
	Size     int64
	Taken    int64  // Milliseconds since 1970, UTC.
	SHA1     []byte // The hash expected of the original file; nil when the listing has none.
	// The listing's hashes: "first" and "second" (field 2.13) and "key" (the dedup key,
	// which the reference client prefers). Each is nil when absent.
	Hashes map[string][]byte
	// Place: small codes beside the location, never coordinates.
	Place string
	// Origin: 1 own upload, 3 from a partner, 4 from a shared album.
	Origin int
	Video  bool
	Motion bool // A photo with a video part (Live Photo, motion photo).
	// Location: Google Photos knows where it was taken.
	Location     bool
	Latitude     float64
	Longitude    float64
	Archived     bool
	Trashed      bool
	Original     bool  // Stored in original quality.
	QuotaBytes   int64 // Storage the account is charged for it.
	NonCanonical bool
}

// ErrGunshotNotFound: the library no longer has what was asked for.
var ErrGunshotNotFound = errors.New("not found (404): moved to the trash or deleted since the photo list was read; read the list again")

// GunshotRateLimitError: Google refused the request for now because there were too many
// (HTTP 429). It is not a fault of the item.
type GunshotRateLimitError struct {
	Host       string
	RetryAfter time.Duration // Zero when Google names no time.
}

func (e *GunshotRateLimitError) Error() string {
	text := "Google is limiting downloads (429 from " + e.Host + ")"
	if e.RetryAfter > 0 {
		text += ", try again in " + e.RetryAfter.Round(time.Second).String()
	}
	return text
}

func rateLimit(resp *http.Response) error {
	e := &GunshotRateLimitError{Host: resp.Request.URL.Hostname()}
	value := resp.Header.Get("Retry-After")
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		e.RetryAfter = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(value); err == nil && time.Until(at) > 0 {
		e.RetryAfter = time.Until(at)
	}
	return e
}

// GunshotDownloadLink is one address in the reply about an item's download.
type GunshotDownloadLink struct {
	Field string // Where the reply holds it, for example "1.5.2.6".
	URL   string
}

// GunshotLibrary reads the library of one account. Safe for concurrent use.
type GunshotLibrary struct {
	api *Api
	mu  sync.Mutex // Guards the sign-in token.
}

func (l *GunshotLibrary) bearer() (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.api.BearerToken()
}

// GunshotOpenLibrary reads the library the credential belongs to. The credential is not
// stored.
func GunshotOpenLibrary(credential string) (*GunshotLibrary, error) {
	api, err := newAPIFromCredential(credential, "")
	if err != nil {
		return nil, err
	}
	return &GunshotLibrary{api: api}, nil
}

// pbField is one field of a protobuf message read without a schema.
type pbField struct {
	num    protowire.Number
	typ    protowire.Type
	number uint64 // Varint and fixed values.
	data   []byte // Length-delimited values.
	raw    []byte // The whole field as sent.
}

func pbParse(b []byte) ([]pbField, error) {
	var fields []pbField
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		f := pbField{num: num, typ: typ}
		var m int
		switch typ {
		case protowire.VarintType:
			f.number, m = protowire.ConsumeVarint(b[n:])
		case protowire.Fixed32Type:
			var v uint32
			v, m = protowire.ConsumeFixed32(b[n:])
			f.number = uint64(v)
		case protowire.Fixed64Type:
			f.number, m = protowire.ConsumeFixed64(b[n:])
		case protowire.BytesType:
			f.data, m = protowire.ConsumeBytes(b[n:])
		default:
			m = protowire.ConsumeFieldValue(num, typ, b[n:])
		}
		if m < 0 {
			return nil, protowire.ParseError(m)
		}
		f.raw = b[:n+m]
		fields = append(fields, f)
		b = b[n+m:]
	}
	return fields, nil
}

// pbGet follows field numbers to the first match.
func pbGet(b []byte, path ...protowire.Number) (pbField, bool) {
	var found pbField
	for i, num := range path {
		fields, err := pbParse(b)
		if err != nil {
			return pbField{}, false
		}
		index := slices.IndexFunc(fields, func(f pbField) bool { return f.num == num })
		if index < 0 {
			return pbField{}, false
		}
		found = fields[index]
		if i < len(path)-1 {
			if found.typ != protowire.BytesType {
				return pbField{}, false
			}
			b = found.data
		}
	}
	return found, true
}

func pbBytes(b []byte, path ...protowire.Number) []byte {
	f, _ := pbGet(b, path...)
	return f.data
}

func pbNumber(b []byte, path ...protowire.Number) uint64 {
	f, _ := pbGet(b, path...)
	return f.number
}

func pbHas(b []byte, path ...protowire.Number) bool {
	_, ok := pbGet(b, path...)
	return ok
}

// pbSet returns message with the string at path replaced by value.
func pbSet(message []byte, value string, path ...protowire.Number) ([]byte, error) {
	fields, err := pbParse(message)
	if err != nil {
		return nil, err
	}
	var out []byte
	found := false
	for _, f := range fields {
		if f.num != path[0] || found || f.typ != protowire.BytesType {
			out = append(out, f.raw...)
			continue
		}
		found = true
		data := []byte(value)
		if len(path) > 1 {
			if data, err = pbSet(f.data, value, path[1:]...); err != nil {
				return nil, err
			}
		}
		out = protowire.AppendBytes(protowire.AppendTag(out, f.num, protowire.BytesType), data)
	}
	if !found {
		return nil, fmt.Errorf("request has no field %d", path[0])
	}
	return out, nil
}

// pbShape describes a message by field numbers, types and lengths, never by values.
func pbShape(b []byte, depth int) string {
	fields, err := pbParse(b)
	if err != nil {
		return ""
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		if len(parts) >= 80 {
			parts = append(parts, "...")
			break
		}
		part := fmt.Sprint(f.num)
		switch {
		case f.typ != protowire.BytesType:
			part += "v"
		case depth > 0 && len(f.data) > 1 && !printable(f.data):
			if inner := pbShape(f.data, depth-1); inner != "" {
				part += "{" + inner + "}"
				break
			}
			fallthrough
		default:
			part += fmt.Sprintf("s%d", len(f.data))
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " ")
}

func printable(b []byte) bool {
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

func (l *GunshotLibrary) post(ctx context.Context, endpoint string, body []byte) ([]byte, error) {
	bearer, err := l.bearer()
	if err != nil {
		return nil, errors.New("Google did not give access to the account")
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		for k, v := range map[string]string{
			"Accept-Encoding":          "gzip",
			"Accept-Language":          l.api.language,
			"Content-Type":             "application/x-protobuf",
			"User-Agent":               l.api.userAgent,
			"Authorization":            "Bearer " + bearer,
			"x-goog-ext-173412678-bin": "CgcIAhClARgC",
			"x-goog-ext-174067345-bin": "CgIIAg==",
		} {
			req.Header.Set(k, v)
		}
		resp, err := l.api.client.Do(req)
		if attempt < 3 && ctx.Err() == nil && ShouldRetry(resp, err) {
			if resp != nil {
				_ = resp.Body.Close()
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(CalculateBackoff(attempt, libraryRetry)):
			}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("request failed: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode == http.StatusTooManyRequests {
			return nil, rateLimit(resp)
		}
		if resp.StatusCode == http.StatusNotFound {
			return nil, ErrGunshotNotFound
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("request failed with status %d", resp.StatusCode)
		}
		data, err := ReadResponseBody(resp)
		if err == nil && len(data) > libraryMaxResponse {
			err = errors.New("response too large")
		}
		return data, err
	}
}

func parseLibraryItem(d []byte) (GunshotLibraryItem, bool) {
	item := GunshotLibraryItem{MediaKey: string(pbBytes(d, 1))}
	if item.MediaKey == "" {
		return item, false
	}
	meta, media := pbBytes(d, 2), pbBytes(d, 5)
	item.Name = string(pbBytes(meta, 4))
	item.Size = int64(pbNumber(meta, 10))
	item.Taken = int64(pbNumber(meta, 7))
	hash := func(b []byte) []byte {
		if len(b) != sha1.Size {
			return nil
		}
		return b
	}
	key := strings.TrimRight(string(pbBytes(meta, 21, 1)), "=")
	decoded, err := base64.RawURLEncoding.DecodeString(key)
	if err != nil {
		decoded = nil
	}
	item.Hashes = map[string][]byte{"first": hash(pbBytes(meta, 13, 1)), "second": hash(pbBytes(meta, 13, 2)), "key": hash(decoded)}
	if item.SHA1 = item.Hashes["key"]; item.SHA1 == nil {
		item.SHA1 = item.Hashes["first"]
	}
	if pbHas(d, 17, 1) {
		item.Place = fmt.Sprintf("17.4=%d 17.6=%d", pbNumber(d, 17, 4), pbNumber(d, 17, 6))
	}
	item.Origin = int(pbNumber(meta, 30, 1))
	item.Trashed = pbNumber(meta, 16, 3) != 0
	item.Original = pbNumber(meta, 35, 3) == 2
	item.QuotaBytes = int64(pbNumber(meta, 35, 2))
	if fields, err := pbParse(meta); err == nil {
		for _, f := range fields {
			if f.num == 5 && pbNumber(f.data, 1) == 27 {
				item.NonCanonical = true
			}
		}
	}
	item.Location = pbHas(d, 17, 1, 1) && pbHas(d, 17, 1, 2)
	if item.Location {
		// Signed degrees times 10^7.
		item.Latitude = float64(int32(uint32(pbNumber(d, 17, 1, 1)))) / 1e7
		item.Longitude = float64(int32(uint32(pbNumber(d, 17, 1, 2)))) / 1e7
	}
	item.Archived = pbNumber(meta, 29, 1) == 1
	item.Video = pbHas(media, 3)
	item.Motion = !item.Video && pbHas(media, 5, 2, 4)
	return item, true
}

// List calls each for every item of the library, page by page.
func (l *GunshotLibrary) List(ctx context.Context, each func(GunshotLibraryItem)) error {
	state, err := base64.StdEncoding.DecodeString(libraryStateRequest)
	if err != nil {
		return err
	}
	page, err := base64.StdEncoding.DecodeString(libraryPageRequest)
	if err != nil {
		return err
	}
	request, seen := state, map[string]bool{}
	for pages := 0; pages < libraryMaxPages; pages++ {
		response, err := l.post(ctx, libraryListEndpoint, request)
		if err != nil {
			return err
		}
		root, ok := pbGet(response, 1)
		if !ok {
			return errors.New("unexpected library reply: " + pbShape(response, 2))
		}
		fields, err := pbParse(root.data)
		if err != nil {
			return err
		}
		token := ""
		for _, f := range fields {
			switch {
			case f.num == 1 && f.typ == protowire.BytesType:
				token = string(f.data)
			case f.num == 2 && f.typ == protowire.BytesType:
				if item, ok := parseLibraryItem(f.data); ok {
					each(item)
				}
			}
		}
		if token == "" {
			return nil
		}
		if seen[token] {
			return errors.New("library listing repeats a page")
		}
		seen[token] = true
		if request, err = pbSet(page, token, 1, 4); err != nil {
			return err
		}
	}
	return errors.New("library listing has too many pages")
}

// FindByHash returns the media key of the library's item with exactly these bytes, or "".
func (l *GunshotLibrary) FindByHash(sum []byte) (string, error) {
	return l.api.FindRemoteMediaByHash(sum)
}

// DownloadLinks asks for the addresses of an item's files, the usual address of the
// original file first.
func (l *GunshotLibrary) DownloadLinks(ctx context.Context, mediaKey string) (links []GunshotDownloadLink, err error) {
	template, err := base64.StdEncoding.DecodeString(downloadRequest)
	if err != nil {
		return nil, err
	}
	request, err := pbSet(template, mediaKey, 1, 1, 1)
	if err != nil {
		return nil, err
	}
	response, err := l.post(ctx, libraryDownloadEndpoint, request)
	if err != nil {
		return nil, err
	}
	var walk func(b []byte, path string, depth int)
	walk = func(b []byte, path string, depth int) {
		fields, err := pbParse(b)
		if err != nil || depth > 8 {
			return
		}
		for _, f := range fields {
			if f.typ != protowire.BytesType {
				continue
			}
			field := fmt.Sprintf("%s%d", path, f.num)
			if bytes.HasPrefix(f.data, []byte("https://")) || bytes.HasPrefix(f.data, []byte("http://")) {
				if printable(f.data) && len(links) < 16 {
					links = append(links, GunshotDownloadLink{field, string(f.data)})
				}
				continue
			}
			walk(f.data, field+".", depth+1)
		}
	}
	walk(response, "", 0)
	slices.SortStableFunc(links, func(a, b GunshotDownloadLink) int {
		return linkRank(a.Field) - linkRank(b.Field)
	})
	return links, nil
}

// linkRank orders addresses: the documented original, the rest of the file block, others.
func linkRank(field string) int {
	switch {
	case field == "1.5.2.6":
		return 0
	case strings.HasPrefix(field, "1.5."):
		return 1
	}
	return 2
}

func allowedDownload(u *url.URL) bool {
	host := "." + strings.ToLower(u.Hostname())
	return slices.Contains(libraryDownloadSchemes, u.Scheme) &&
		slices.ContainsFunc(libraryDownloadHosts, func(suffix string) bool { return strings.HasSuffix(host, suffix) })
}

// Download writes the file at link to w, at most max bytes, and returns its size.
func (l *GunshotLibrary) Download(ctx context.Context, link string, w io.Writer, max int64, progress func(done, total int64)) (int64, error) {
	u, err := url.Parse(link)
	if err != nil || !allowedDownload(u) {
		return 0, errors.New("download address is not a Google address")
	}
	client := *l.api.client
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !allowedDownload(req.URL) {
			return errors.New("download redirected to an unexpected address")
		}
		return nil
	}
	// The address usually carries its own permission; the sign-in is added only when
	// Google asks for it.
	for _, signed := range []bool{false, true} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("User-Agent", l.api.userAgent)
		if signed {
			bearer, err := l.bearer()
			if err != nil {
				return 0, errors.New("Google did not give access to the account")
			}
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, errors.New("download failed")
		}
		if !signed && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			_ = resp.Body.Close()
			continue
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode == http.StatusTooManyRequests {
			return 0, rateLimit(resp)
		}
		if resp.StatusCode != http.StatusOK {
			return 0, fmt.Errorf("download failed with status %d", resp.StatusCode)
		}
		if resp.ContentLength > max {
			return 0, errors.New("file is too large")
		}
		var done int64
		buffer := make([]byte, 256<<10)
		for {
			n, readErr := resp.Body.Read(buffer)
			if n > 0 {
				if done+int64(n) > max {
					return done, errors.New("file is too large")
				}
				if _, err := w.Write(buffer[:n]); err != nil {
					return done, err
				}
				done += int64(n)
				progress(done, resp.ContentLength)
			}
			if readErr == io.EOF {
				return done, nil
			}
			if readErr != nil {
				return done, errors.New("download was interrupted")
			}
		}
	}
	return 0, errors.New("download was refused")
}
