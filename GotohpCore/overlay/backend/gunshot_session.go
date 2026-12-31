package backend

// One account kept open across many files (the Mac copy tool): the sign-in token is asked
// for once and reused until it expires, not for every file as GunshotUpload does.

import (
	"context"
	"errors"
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

// ErrGunshotNotPair: two files that are not the still and video of one Live Photo.
var ErrGunshotNotPair = errors.New("not a Live Photo pair")

// Upload sends one file, or a Live Photo's still and video, in original quality through
// the Pixel profile.
func (s *GunshotSession) Upload(ctx context.Context, paths []string) error {
	opts := UploadOptions{Threads: 1, ForceUpload: true, PairLivePhotos: len(paths) == 2, SkipIncompleteLivePhotos: true}
	items, warnings := ClassifyUploadWork(paths, LivePhotoClassificationOptions{Enabled: len(paths) == 2, SkipIncomplete: true, Cancelled: func() bool { return ctx.Err() != nil }}, nil)
	if len(warnings) > 0 || len(items) != 1 || (len(paths) == 2 && items[0].Kind != UploadWorkLivePhoto) {
		return ErrGunshotNotPair
	}
	api, err := s.use(ctx)
	if err != nil {
		return err
	}
	_, err = gunshotUploadWorkItem(ctx, api, items[0], opts, NopReporter{})
	return err
}
