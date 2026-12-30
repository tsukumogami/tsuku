package actions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/ProtonMail/gopenpgp/v2/crypto"
)

// SignatureFingerprintParam names the fingerprint of the key a download is
// signed with, in a recipe's step and in the plan made from it. In a plan it
// says that the signature was checked while the plan was made.
const SignatureFingerprintParam = "signature_key_fingerprint"

// signatureParams are the parameters a download step names its signature with.
// They only work together.
var signatureParams = []string{"signature_url", "signature_key_url", SignatureFingerprintParam}

// NamesSignature reports whether the step has any of the signature parameters.
// An incomplete set counts, so that it ends in an error and isn't passed over.
func NamesSignature(params map[string]interface{}) bool {
	for _, name := range signatureParams {
		if _, ok := params[name]; ok {
			return true
		}
	}
	return false
}

// detachedSignature is a fetched signature and the key it has to be made with.
type detachedSignature struct {
	data []byte
	key  *crypto.Key
	// refetchKey gets the key from its address again, and save caches it. It's
	// nil once the key comes from there.
	refetchKey func(context.Context) (key *crypto.Key, save func(), err error)
}

// fetchDetachedSignature fetches the signature a step names, and its key, which
// must have the fingerprint the step names.
func fetchDetachedSignature(ctx context.Context, params map[string]interface{}, vars map[string]string, keyCacheDir string) (*detachedSignature, error) {
	var missing []string
	for _, name := range signatureParams {
		if value, _ := GetString(params, name); value == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("incomplete signature verification: missing %s", strings.Join(missing, ", "))
	}
	signatureURL, _ := GetString(params, "signature_url")
	keyURL, _ := GetString(params, "signature_key_url")
	fingerprint, _ := GetString(params, SignatureFingerprintParam)
	fingerprint, err := ParseFingerprint(fingerprint)
	if err != nil {
		return nil, err
	}

	data, err := FetchSignature(ctx, ExpandVars(signatureURL, vars))
	if err != nil {
		return nil, err
	}
	keys := NewPGPKeyCache(keyCacheDir)
	fetchKey := func(ctx context.Context) (*crypto.Key, func(), error) {
		key, armoredKey, err := keys.fetchKey(ctx, ExpandVars(keyURL, vars), fingerprint)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to get signing key: %w", err)
		}
		return key, func() { keys.save(fingerprint, armoredKey) }, nil
	}
	if key, err := keys.loadFromCache(fingerprint); err == nil {
		return &detachedSignature{data: data, key: key, refetchKey: fetchKey}, nil
	}
	key, save, err := fetchKey(ctx)
	if err != nil {
		return nil, err
	}
	save()
	return &detachedSignature{data: data, key: key}, nil
}

// verify checks a file against the signature. A publisher can add a signing
// subkey to its key, so when a cached key doesn't fit, the key is fetched again
// before the signature counts as wrong. Its address may serve an older copy, so
// the new key replaces the cached one only when it fits or tells of a
// revocation, and one that lacks a revocation the cached key has is refused.
func (s *detachedSignature) verify(ctx context.Context, filePath string) error {
	err := VerifyPGPSignature(ctx, filePath, s.data, s.key)
	if err == nil || s.refetchKey == nil || errors.Is(err, errSignerRevoked) {
		return err
	}
	key, save, fetchErr := s.refetchKey(ctx)
	if fetchErr != nil {
		return fmt.Errorf("%w (with the cached key; a new one: %w)", err, fetchErr)
	}
	if dropsRevocation(s.key, key) {
		return fmt.Errorf("%w (with the cached key; the one at its address lacks a revocation that the cached key has)", err)
	}
	if err := VerifyPGPSignature(ctx, filePath, s.data, key); err != nil {
		if errors.Is(err, errSignerRevoked) {
			save()
			s.key, s.refetchKey = key, nil
		}
		return err
	}
	save()
	s.key, s.refetchKey = key, nil
	return nil
}

// resolveSigned is ResolveFirstAvailable for a step that names a signature: the
// file it returns, cached or downloaded, has been checked against it. The same
// signature holds for every source, and a file that doesn't match it stops the
// walk, so a wrong file at one address isn't covered up by the next.
//
// On an error the cache holds nothing for any of the sources.
func resolveSigned(ctx *EvalContext, params map[string]interface{}, vars map[string]string, sources []string) (result *DownloadResult, servingURL string, fromCache bool, err error) {
	forget := func() {
		if ctx.DownloadCache != nil {
			for _, source := range sources {
				ctx.DownloadCache.invalidate(source)
			}
		}
	}
	defer func() {
		if err != nil {
			forget()
		}
	}()

	keyCacheDir := ctx.KeyCacheDir
	if keyCacheDir == "" {
		keyCacheDir, err = os.MkdirTemp("", "tsuku-keys-")
		if err != nil {
			return nil, "", false, fmt.Errorf("failed to create key directory: %w", err)
		}
		defer os.RemoveAll(keyCacheDir)
	}

	ctx.GetReporter().Status("Checking the signature...")
	sig, err := fetchDetachedSignature(ctx.Context, params, vars, keyCacheDir)
	if err != nil {
		return nil, "", false, err
	}

	result, servingURL, fromCache, err = ResolveFirstAvailable(ctx.Context, ctx.Downloader, ctx.DownloadCache, sources)
	if err != nil {
		return nil, "", false, err
	}
	if fromCache {
		if sig.verify(ctx.Context, ctx.DownloadCache.cachedFile(servingURL)) == nil {
			return result, servingURL, true, nil
		}
		// The cached copy may be damaged or out of date: fetch the file anew.
		forget()
		result, servingURL, err = DownloadFirstAvailable(ctx.Context, ctx.Downloader, sources)
		if err != nil {
			return nil, "", false, err
		}
	}
	if err = sig.verify(ctx.Context, result.AssetPath); err != nil {
		_ = result.Cleanup()
		return nil, "", false, fmt.Errorf("%s doesn't match its signature: %w", servingURL, err)
	}
	return result, servingURL, false, nil
}
