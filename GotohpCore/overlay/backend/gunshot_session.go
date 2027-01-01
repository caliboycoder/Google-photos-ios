package backend

// One account kept open across many files (the Mac copy tool): the sign-in token is asked
// for once and reused until it expires, not for every file as GunshotUpload does.

import (
	"context"
	"errors"
	"strings"
	"sync"
)

// GunshotSession uploads to, and looks up in, one account. Safe for concurrent use.
type GunshotSession struct {
	mu  sync.Mutex
	api *Api
}

// GunshotOpenSession opens the account the credential belongs to. The credential is not
// stored.
func GunshotOpenSession(credential string) (*GunshotSession, error) {
	api, err := newAPIFromCredential(credential, "")
	if err != nil {
		return nil, err
	}
	return &GunshotSession{api: api}, nil
}

// use returns a client of its own for one operation, with a current token.
func (s *GunshotSession) use(ctx context.Context) (*Api, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.api.BearerToken(); err != nil {
		return nil, errors.New("Google did not give access to the account; sign in again")
	}
	api := *s.api
	client := *s.api.client
	client.Transport = contextTransport{ctx, s.api.client.Transport}
	api.client = &client
	return &api, nil
}

// Has reports whether the account holds an item whose file has exactly this SHA-1.
func (s *GunshotSession) Has(ctx context.Context, sha1 []byte) (bool, error) {
	api, err := s.use(ctx)
	if err != nil {
		return false, err
	}
	key, err := api.FindRemoteMediaByHash(sha1)
	return key != "", err
}

// ErrGunshotNotPair: Google does not link the two files as one Live Photo.
var ErrGunshotNotPair = errors.New("not a Live Photo pair")

// GunshotIsLivePair reports whether the still and the video carry the same Apple Live
// Photo tag, as a camera writes them.
func GunshotIsLivePair(paths []string) bool {
	if len(paths) != 2 {
		return false
	}
	items, warnings := ClassifyUploadWork(paths, LivePhotoClassificationOptions{Enabled: true, SkipIncomplete: true}, nil)
	return len(warnings) == 0 && len(items) == 1 && items[0].Kind == UploadWorkLivePhoto
}

// Upload sends one file, or a still and video the source lists as one Live Photo, in
// original quality through the Pixel profile. The still comes first.
//
// A pair is linked even when its tags differ: Google serves such Live Photos, and the
// tags are not part of the request that links two files.
func (s *GunshotSession) Upload(ctx context.Context, paths []string) error {
	var item UploadWorkItem
	switch len(paths) {
	case 1:
		item = UploadWorkItem{Kind: UploadWorkSingle, Single: &SingleMedia{Path: paths[0]}}
	case 2:
		item = UploadWorkItem{Kind: UploadWorkLivePhoto, LivePhoto: &LivePhotoPair{PhotoPath: paths[0], VideoPath: paths[1]}}
	default:
		return errors.New("a file or a pair is expected")
	}
	api, err := s.use(ctx)
	if err != nil {
		return err
	}
	opts := UploadOptions{Threads: 1, ForceUpload: true}
	_, err = gunshotUploadWorkItem(ctx, api, item, opts, NopReporter{})
	// Google refusing to link a pair whose tags differ would fail the same way every
	// time; the two files are then sent on their own.
	if err != nil && len(paths) == 2 && ctx.Err() == nil && isLinkRefusal(err) && !GunshotIsLivePair(paths) {
		return ErrGunshotNotPair
	}
	return err
}

// isLinkRefusal: both files arrived and Google answered the request linking them with a
// no. A dropped connection or a busy server is not that.
func isLinkRefusal(err error) bool {
	text := err.Error()
	linking := strings.HasPrefix(text, "commit Live Photo:") || strings.HasPrefix(text, "update existing photo to Live:")
	return linking && (strings.Contains(text, "request failed with status 400") || strings.Contains(text, "upload rejected by API"))
}
