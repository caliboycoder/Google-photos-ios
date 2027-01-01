package backend

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

// pbm builds a message from field number and value pairs.
func pbm(pairs ...any) []byte {
	var b []byte
	for i := 0; i < len(pairs); i += 2 {
		num := protowire.Number(pairs[i].(int))
		switch v := pairs[i+1].(type) {
		case int:
			b = protowire.AppendVarint(protowire.AppendTag(b, num, protowire.VarintType), uint64(v))
		case string:
			b = protowire.AppendString(protowire.AppendTag(b, num, protowire.BytesType), v)
		case []byte:
			b = protowire.AppendBytes(protowire.AppendTag(b, num, protowire.BytesType), v)
		}
	}
	return b
}

func testLibrary(t *testing.T, handler http.Handler) *GunshotLibrary {
	t.Helper()
	server := httptest.NewServer(handler)
	list, download, hosts, schemes, retry := libraryListEndpoint, libraryDownloadEndpoint, libraryDownloadHosts, libraryDownloadSchemes, libraryRetry
	libraryListEndpoint, libraryDownloadEndpoint = server.URL+"/list", server.URL+"/prepare"
	libraryDownloadHosts, libraryDownloadSchemes = []string{".127.0.0.1"}, []string{"http"}
	libraryRetry = RetryConfig{InitialDelay: 10 * time.Millisecond, MaxDelay: 10 * time.Millisecond}
	t.Cleanup(func() {
		server.Close()
		libraryListEndpoint, libraryDownloadEndpoint, libraryDownloadHosts, libraryDownloadSchemes, libraryRetry = list, download, hosts, schemes, retry
	})
	return &GunshotLibrary{api: &Api{client: server.Client(), authData: "Email=a@example.com", language: "en_US",
		userAgent: "test", authResponseCache: map[string]string{"Expiry": "9999999999", "Auth": "token"}}}
}

// The requests are the reference client's, with the token and the key filled in.
func TestLibraryRequestsMatchTheReference(t *testing.T) {
	for _, c := range []struct {
		template, golden, value string
		path                    []protowire.Number
	}{
		{libraryPageRequest, goldenPageToken, "resume-abc", []protowire.Number{1, 4}},
		{downloadRequest, goldenDownloadKey, "AF1QipKEY", []protowire.Number{1, 1, 1}},
	} {
		template, _ := base64.StdEncoding.DecodeString(c.template)
		golden, _ := base64.StdEncoding.DecodeString(c.golden)
		got, err := pbSet(template, c.value, c.path...)
		if err != nil || !bytes.Equal(got, golden) {
			t.Fatalf("%v: %v, %d bytes, want %d", c.path, err, len(got), len(golden))
		}
	}
	if _, err := base64.StdEncoding.DecodeString(libraryStateRequest); err != nil {
		t.Fatal(err)
	}
}

func TestLibraryListReadsEveryPage(t *testing.T) {
	hash := sha1.Sum([]byte("original"))
	other := sha1.Sum([]byte("other"))
	first := pbm(1, "key-1", 2, pbm(4, "IMG_1.HEIC", 7, 1700000000000, 10, 8, 13, pbm(1, other[:], 2, other[:]),
		21, pbm(1, base64.RawURLEncoding.EncodeToString(hash[:])),
		30, pbm(1, 3), 35, pbm(2, 8, 3, 2), 5, pbm(1, 27)), 5, pbm(1, 1, 2, pbm(1, "x"), 5, pbm(2, pbm(4, pbm(1, 1)))),
		17, pbm(1, pbm(1, 129000000, 2, 3519967296), 4, 2, 6, 1))
	second := pbm(1, "key-2", 2, pbm(4, "VID.MOV", 10, 9, 16, pbm(3, 1),
		21, pbm(1, base64.RawURLEncoding.EncodeToString(hash[:]))), 5, pbm(3, pbm(1, 1)))
	calls := 0
	library := testLibrary(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls++
		if r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("x-goog-ext-173412678-bin") == "" {
			t.Errorf("headers %v", r.Header)
		}
		switch calls {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable) // Tried again.
		case 2:
			w.Write(pbm(1, pbm(1, "next-page", 6, "sync", 2, first)))
		default:
			if string(pbBytes(body, 1, 4)) != "next-page" {
				t.Errorf("page token %q", pbBytes(body, 1, 4))
			}
			w.Write(pbm(1, pbm(2, second, 2, pbm(2, pbm()))))
		}
	}))
	var items []GunshotLibraryItem
	if err := library.List(context.Background(), func(i GunshotLibraryItem) { items = append(items, i) }); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || len(items) != 2 {
		t.Fatalf("%d calls, %d items", calls, len(items))
	}
	a, b := items[0], items[1]
	// The dedup key is preferred, as the reference client does.
	if !bytes.Equal(a.Hashes["first"], other[:]) || !bytes.Equal(a.Hashes["second"], other[:]) || !bytes.Equal(a.Hashes["key"], hash[:]) ||
		a.Place != "17.4=2 17.6=1" || a.Latitude != 12.9 || a.Longitude != -77.5 || b.Hashes["first"] != nil {
		t.Fatalf("hashes %v %q", a.Hashes, a.Place)
	}
	if a.MediaKey != "key-1" || a.Name != "IMG_1.HEIC" || a.Size != 8 || a.Taken != 1700000000000 || !bytes.Equal(a.SHA1, hash[:]) ||
		a.Origin != 3 || !a.Original || a.QuotaBytes != 8 || !a.NonCanonical || !a.Location || a.Video || !a.Motion || a.Trashed {
		t.Fatalf("photo %+v", a)
	}
	if !b.Video || b.Motion || b.Location || !b.Trashed || !bytes.Equal(b.SHA1, hash[:]) || b.NonCanonical || b.Original {
		t.Fatalf("video %+v", b)
	}
	// A listing that never ends is stopped.
	loop := testLibrary(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(pbm(1, pbm(1, "same"))) }))
	if err := loop.List(context.Background(), func(GunshotLibraryItem) {}); err == nil {
		t.Fatal("repeated page accepted")
	}
}

func TestLibraryDownload(t *testing.T) {
	var base string
	library := testLibrary(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base = "http://" + r.Host
		switch r.URL.Path {
		case "/prepare":
			body, _ := io.ReadAll(r.Body)
			if string(pbBytes(body, 1, 1, 1)) != "key-1" {
				t.Errorf("media key %q", pbBytes(body, 1, 1, 1))
			}
			w.Write(pbm(1, pbm(3, pbm(1, base+"/thumb"), 5, pbm(2, pbm(5, base+"/edited", 6, base+"/signed")))))
		case "/signed": // Answers only with the sign-in.
			if r.Header.Get("Authorization") == "" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Write([]byte("original"))
		case "/limited":
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
		case "/away":
			http.Redirect(w, r, "http://example.com/", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	links, err := library.DownloadLinks(context.Background(), "key-1")
	if err != nil {
		t.Fatal(err)
	}
	var fields []string
	for _, l := range links {
		fields = append(fields, l.Field)
	}
	if !slices.Equal(fields, []string{"1.5.2.6", "1.5.2.5", "1.3.1"}) {
		t.Fatalf("links %v", fields)
	}
	var out bytes.Buffer
	n, err := library.Download(context.Background(), links[0].URL, &out, 100, func(int64, int64) {})
	if err != nil || n != 8 || out.String() != "original" {
		t.Fatalf("%d %v %q", n, err, out.String())
	}
	var limited *GunshotRateLimitError
	if _, err := library.Download(context.Background(), base+"/limited", io.Discard, 100, func(int64, int64) {}); !errors.As(err, &limited) ||
		limited.RetryAfter != 2*time.Minute || limited.Host != "127.0.0.1" {
		t.Fatalf("rate limit: %v", err)
	}
	for _, link := range []string{base + "/away", base + "/gone", "https://example.com/x", "file:///etc/hosts"} {
		if _, err := library.Download(context.Background(), link, io.Discard, 100, func(int64, int64) {}); err == nil {
			t.Fatalf("downloaded %s", link)
		}
	}
	if _, err := library.Download(context.Background(), links[0].URL, io.Discard, 4, func(int64, int64) {}); err == nil {
		t.Fatal("over the size limit")
	}
}
