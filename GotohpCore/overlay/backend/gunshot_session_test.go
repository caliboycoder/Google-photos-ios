package backend

import (
	"app/generated"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
)

// A still and video the source lists together are linked even without matching Apple tags;
// only Google's refusal sends them on their own, never a busy server.
func TestSessionLinksListedPairs(t *testing.T) {
	GunshotSetNativeBearerProvider(func(string) (string, error) { return "fixture-token", nil })
	t.Cleanup(func() { GunshotSetNativeBearerProvider(nil) })
	dir := t.TempDir()
	paths := []string{filepath.Join(dir, "IMG.HEIC"), filepath.Join(dir, "IMG.mov")}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte(path), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if GunshotIsLivePair(paths) || GunshotIsLivePair(paths[:1]) {
		t.Fatal("untagged files reported as a camera pair")
	}
	for _, c := range []struct {
		status            int
		notPair, accepted bool
	}{{http.StatusOK, false, true}, {http.StatusBadRequest, true, false}, {http.StatusServiceUnavailable, false, false}} {
		session, err := GunshotOpenSession("Email=test%40example.com&gunshot_native_id=fixture")
		if err != nil {
			t.Fatal(err)
		}
		session.api.commitRetryConfig = &RetryConfig{MaxRetries: 0}
		linked := 0
		session.api.client.Transport = gunshotRoundTripper(func(r *http.Request) (*http.Response, error) {
			body, _ := io.ReadAll(r.Body)
			status, message := http.StatusOK, proto.Message(&generated.CommitToken{})
			header := make(http.Header)
			switch {
			case strings.HasSuffix(r.URL.Path, "/5084965799730810217"):
				message = &generated.RemoteMatches{}
			case r.Method == http.MethodPost && r.URL.Path == "/data/upload/uploadmedia/interactive":
				header.Set("X-GUploader-UploadID", "id")
			case r.Method == http.MethodPut:
				message = &generated.CommitToken{Field1: 2, Field2: []byte("token")}
			case strings.HasSuffix(r.URL.Path, "/16538846908252377752"):
				var request generated.CreateMediaItemsRequest
				if err := proto.Unmarshal(body, &request); err != nil || len(request.BlueprintArray) != 1 || request.BlueprintArray[0].LivePhotoInfo == nil {
					t.Errorf("not one linked pair: %v", err)
				}
				linked++
				status = c.status
				message = &generated.CreateMediaItemsResponse{Item: []*generated.CreateMediaItemResponseItem{{ResultItem: &generated.CreateMediaItemResult{MediaKey: "key"}}}}
			default:
				t.Errorf("unexpected request %s", r.URL.Path)
			}
			data, err := proto.Marshal(message)
			return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(data))}, err
		})
		err = session.Upload(context.Background(), paths)
		if linked != 1 || (err == nil) != c.accepted || errors.Is(err, ErrGunshotNotPair) != c.notPair {
			t.Fatalf("status %d: %d links, %v", c.status, linked, err)
		}
	}
}
