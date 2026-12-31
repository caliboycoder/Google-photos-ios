package backend

import (
	"context"
	"fmt"
	"sync"
)

// Accounts that receive copies ("Copy to other accounts"). Their credentials are kept by
// the service in its own file, never in the account store, so adding one does not replace
// or select the account Google Photos backs up to. NewApi finds them by the name the
// service registers ("copy:<email>").
var copyCredentials struct {
	sync.RWMutex
	byName map[string]string
}

// GunshotSetCopyCredential registers a copy account's credential; "" removes it.
func GunshotSetCopyCredential(name, credential string) {
	copyCredentials.Lock()
	defer copyCredentials.Unlock()
	if credential == "" {
		delete(copyCredentials.byName, name)
		return
	}
	if copyCredentials.byName == nil {
		copyCredentials.byName = map[string]string{}
	}
	copyCredentials.byName[name] = credential
}

func gunshotCopyCredential(name string) (string, bool) {
	copyCredentials.RLock()
	defer copyCredentials.RUnlock()
	c, ok := copyCredentials.byName[name]
	return c, ok
}

// GunshotExchangeCopyAccount exchanges an Embedded Setup oauth_token for a Google Photos
// credential and checks Google Photos accepts it. Unlike AddGoogleAccount it neither
// saves nor selects the account. It makes network requests.
func GunshotExchangeCopyAccount(ctx context.Context, oauthToken string) (string, string, error) {
	token, err := normalizeOAuthToken(oauthToken)
	if err != nil {
		return "", "", err
	}
	client, err := newGoogleAuthHTTPClient("")
	if err != nil {
		return "", "", fmt.Errorf("prepare Google authentication: %w", err)
	}
	androidID, err := generateAndroidID()
	if err != nil {
		return "", "", fmt.Errorf("generate Android ID: %w", err)
	}
	exchange, err := exchangeEmbeddedSetupToken(ctx, client, embeddedSetupAuthEndpoint, token, androidID)
	if err != nil {
		return "", "", err
	}
	credential := buildGooglePhotosCredential(exchange.Email, exchange.MasterToken, androidID)
	if err := validateGooglePhotosCredential(credential, ""); err != nil {
		return "", "", fmt.Errorf("Google Photos rejected the new credential: %w", err)
	}
	return exchange.Email, credential, nil
}
