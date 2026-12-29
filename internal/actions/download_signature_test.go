package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/ProtonMail/gopenpgp/v2/armor"
	"github.com/ProtonMail/gopenpgp/v2/constants"
	"github.com/ProtonMail/gopenpgp/v2/crypto"
)

// signedRelease is a local server with a signed file, and what a plan needs to
// fetch it. A test changes what the server holds before it makes the plan.
type signedRelease struct {
	files    map[string][]byte // served by path; a missing one is a 404
	requests map[string]int
	params   map[string]interface{}
	ctx      *EvalContext
	cacheDir string
	keyDir   string
	tempDir  string
	url      string
}

// Download fetches from the server the way the plan-time downloader does: into
// a folder of its own, with the checksum of what it wrote.
func (s *signedRelease) Download(ctx context.Context, url string) (*DownloadResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("bad status: %s", resp.Status)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(s.tempDir, "download-")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "file")
	if err := os.WriteFile(path, data, 0600); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return &DownloadResult{AssetPath: path, Checksum: hex.EncodeToString(sum[:]), Size: int64(len(data))}, nil
}

func newTestKey(t *testing.T) *crypto.Key {
	t.Helper()
	key, err := crypto.GenerateKey("Test", "test@example.com", "x25519", 0)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func armoredPublicKey(t *testing.T, key *crypto.Key) []byte {
	t.Helper()
	armored, err := key.GetArmoredPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	return []byte(armored)
}

func signWith(t *testing.T, key *crypto.Key, data string) []byte {
	t.Helper()
	ring, err := crypto.NewKeyRing(key)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := ring.SignDetached(crypto.NewPlainMessageFromString(data))
	if err != nil {
		t.Fatal(err)
	}
	armored, err := sig.GetArmored()
	if err != nil {
		t.Fatal(err)
	}
	return []byte(armored)
}

func newSignedRelease(t *testing.T) *signedRelease {
	t.Helper()
	key := newTestKey(t)
	s := &signedRelease{
		files: map[string][]byte{
			"/tool-1.0.0.tar.gz":     []byte("good"),
			"/tool-1.0.0.tar.gz.asc": signWith(t, key, "good"),
			"/key.asc":               armoredPublicKey(t, key),
		},
		requests: map[string]int{},
		cacheDir: filepath.Join(t.TempDir(), "downloads"),
		keyDir:   filepath.Join(t.TempDir(), "keys"),
		tempDir:  t.TempDir(),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests[r.URL.Path]++
		data, ok := s.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	s.url = server.URL
	s.params = map[string]interface{}{
		"url":                       server.URL + "/tool-{version}.tar.gz",
		"signature_url":             server.URL + "/tool-{version}.tar.gz.asc",
		"signature_key_url":         server.URL + "/key.asc",
		"signature_key_fingerprint": NormalizeFingerprint(key.GetFingerprint()),
	}
	s.ctx = &EvalContext{
		Context:       context.Background(),
		Version:       "1.0.0",
		OS:            "linux",
		Arch:          "amd64",
		Downloader:    s,
		DownloadCache: NewDownloadCache(s.cacheDir),
		KeyCacheDir:   s.keyDir,
	}
	return s
}

func (s *signedRelease) plan() ([]Step, error) {
	return (&DownloadAction{}).Decompose(s.ctx, s.params)
}

// mustStop makes the plan, wants an error that says why, and checks that
// nothing stays behind that a later run would take.
func (s *signedRelease) mustStop(t *testing.T, want string) {
	t.Helper()
	steps, err := s.plan()
	if err == nil {
		t.Fatalf("the plan was made: %v", steps)
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to contain %q", err, want)
	}
	for _, dir := range []string{s.cacheDir, s.tempDir} {
		if left := filesBelow(t, dir); len(left) > 0 {
			t.Errorf("files left behind: %v", left)
		}
	}
}

func filesBelow(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestDownloadDecompose_Signature(t *testing.T) {
	t.Run("a valid signature gives the usual plan", func(t *testing.T) {
		s := newSignedRelease(t)
		steps, err := s.plan()
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte("good"))
		if len(steps) != 1 || steps[0].Action != "download_file" || steps[0].Checksum != hex.EncodeToString(sum[:]) {
			t.Errorf("steps = %+v", steps)
		}
		if got := steps[0].Params[SignatureFingerprintParam]; got != s.params[SignatureFingerprintParam] {
			t.Errorf("the plan names the key %v, want %v", got, s.params[SignatureFingerprintParam])
		}
		for _, name := range []string{"signature_url", "signature_key_url"} {
			if _, ok := steps[0].Params[name]; ok {
				t.Errorf("the plan carries %s", name)
			}
		}
		if _, hit, err := s.ctx.DownloadCache.Lookup(s.url + "/tool-1.0.0.tar.gz"); err != nil || !hit {
			t.Errorf("the checked file isn't in the cache: hit=%v err=%v", hit, err)
		}
		if left := filesBelow(t, s.tempDir); len(left) > 0 {
			t.Errorf("files left behind: %v", left)
		}
	})

	t.Run("a file with another content stops the plan", func(t *testing.T) {
		s := newSignedRelease(t)
		s.files["/tool-1.0.0.tar.gz"] = []byte("evil")
		s.mustStop(t, "signature verification failed")
	})

	t.Run("a signature by another key stops the plan", func(t *testing.T) {
		s := newSignedRelease(t)
		s.files["/tool-1.0.0.tar.gz.asc"] = signWith(t, newTestKey(t), "good")
		s.mustStop(t, "signature verification failed")
	})

	t.Run("something that isn't a signature stops the plan", func(t *testing.T) {
		s := newSignedRelease(t)
		s.files["/tool-1.0.0.tar.gz.asc"] = []byte("<html>not found</html>")
		s.mustStop(t, "signature verification failed")
	})

	t.Run("a signature that can't be fetched stops the plan", func(t *testing.T) {
		s := newSignedRelease(t)
		delete(s.files, "/tool-1.0.0.tar.gz.asc")
		s.mustStop(t, "failed to fetch the signature from "+s.url+"/tool-1.0.0.tar.gz.asc: HTTP 404; try again later")
	})

	t.Run("a key that can't be fetched stops the plan", func(t *testing.T) {
		s := newSignedRelease(t)
		delete(s.files, "/key.asc")
		s.mustStop(t, "failed to fetch the key from "+s.url+"/key.asc: HTTP 404; try again later")
	})

	t.Run("a key server that can't be reached stops the plan", func(t *testing.T) {
		s := newSignedRelease(t)
		closed := httptest.NewServer(http.NotFoundHandler())
		closed.Close()
		s.params["signature_key_url"] = closed.URL + "/key.asc?token=hidden"
		s.mustStop(t, "failed to fetch the key from "+closed.URL+"/key.asc: ")
		if _, err := s.plan(); err == nil || strings.Contains(err.Error(), "hidden") {
			t.Errorf("error = %v, want one without the query of the address", err)
		}
	})

	t.Run("a key with another fingerprint stops the plan", func(t *testing.T) {
		s := newSignedRelease(t)
		other := newTestKey(t)
		s.files["/key.asc"] = armoredPublicKey(t, other)
		s.files["/tool-1.0.0.tar.gz.asc"] = signWith(t, other, "good")
		s.mustStop(t, "fingerprint mismatch")
	})

	t.Run("a plan without a download stops", func(t *testing.T) {
		s := newSignedRelease(t)
		s.ctx.Downloader = nil
		s.mustStop(t, "can't check the signature")
	})

	for _, missing := range []string{"signature_url", "signature_key_url", "signature_key_fingerprint"} {
		t.Run("a step without its "+missing+" stops the plan", func(t *testing.T) {
			s := newSignedRelease(t)
			delete(s.params, missing)
			s.mustStop(t, "missing "+missing)
		})
	}

	t.Run("an empty field counts as missing", func(t *testing.T) {
		s := newSignedRelease(t)
		s.params["signature_url"] = ""
		s.mustStop(t, "missing signature_url")
	})
}

func TestDownloadDecompose_SignatureOfFallback(t *testing.T) {
	withFallback := func(t *testing.T, content string) *signedRelease {
		s := newSignedRelease(t)
		delete(s.files, "/tool-1.0.0.tar.gz")
		s.files["/mirror/tool-1.0.0.tar.gz"] = []byte(content)
		s.params["fallback_urls"] = []interface{}{s.url + "/mirror/tool-{version}.tar.gz"}
		return s
	}

	t.Run("the signed file is accepted", func(t *testing.T) {
		if _, err := withFallback(t, "good").plan(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("another file stops the plan", func(t *testing.T) {
		withFallback(t, "evil").mustStop(t, "signature verification failed")
	})
	t.Run("a wrong file at the main address isn't passed over", func(t *testing.T) {
		s := withFallback(t, "good")
		s.files["/tool-1.0.0.tar.gz"] = []byte("evil")
		s.mustStop(t, "signature verification failed")
		if n := s.requests["/mirror/tool-1.0.0.tar.gz"]; n != 0 {
			t.Errorf("the fallback address was asked %d times", n)
		}
	})
}

func TestDownloadDecompose_SignatureOfCachedFile(t *testing.T) {
	// cached puts content into the download cache, as an earlier run would.
	cached := func(t *testing.T, s *signedRelease, content string) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := s.ctx.DownloadCache.Save(s.url+"/tool-1.0.0.tar.gz", file, ""); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("the signed file is taken without another download", func(t *testing.T) {
		s := newSignedRelease(t)
		cached(t, s, "good")
		steps, err := s.plan()
		if err != nil {
			t.Fatal(err)
		}
		if n := s.requests["/tool-1.0.0.tar.gz"]; n != 0 {
			t.Errorf("the file was downloaded %d times", n)
		}
		if n := s.requests["/tool-1.0.0.tar.gz.asc"]; n != 1 {
			t.Errorf("the signature was fetched %d times, want 1", n)
		}
		if steps[0].Checksum == "" {
			t.Error("the plan has no checksum")
		}
	})

	t.Run("another file is replaced by a new download", func(t *testing.T) {
		s := newSignedRelease(t)
		cached(t, s, "evil")
		steps, err := s.plan()
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte("good"))
		if steps[0].Checksum != hex.EncodeToString(sum[:]) {
			t.Errorf("checksum = %s, want the new file's", steps[0].Checksum)
		}
		got, hit, err := s.ctx.DownloadCache.Lookup(s.url + "/tool-1.0.0.tar.gz")
		if err != nil || !hit || got.Checksum != steps[0].Checksum {
			t.Errorf("the cache holds %+v (hit=%v err=%v), want the new file", got, hit, err)
		}
	})

	t.Run("another file is gone when the new download is wrong too", func(t *testing.T) {
		s := newSignedRelease(t)
		cached(t, s, "evil")
		s.files["/tool-1.0.0.tar.gz"] = []byte("evil")
		s.mustStop(t, "signature verification failed")
	})

	t.Run("a file isn't taken when the signature can't be fetched", func(t *testing.T) {
		s := newSignedRelease(t)
		cached(t, s, "evil")
		delete(s.files, "/tool-1.0.0.tar.gz.asc")
		s.mustStop(t, "failed to fetch the signature")
	})
}

// keyFile armors several public keys in one block, as a publisher does that
// keeps its older keys beside the current one.
func keyFile(t *testing.T, keys ...*crypto.Key) []byte {
	t.Helper()
	var all []byte
	for _, key := range keys {
		public, err := key.GetPublicKey()
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, public...)
	}
	armored, err := armor.ArmorWithType(all, constants.PublicKeyHeader)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(armored)
}

func TestDownloadDecompose_KeyFileWithSeveralKeys(t *testing.T) {
	older, current := newTestKey(t), newTestKey(t)
	release := func(t *testing.T, signer *crypto.Key) *signedRelease {
		s := newSignedRelease(t)
		s.files["/key.asc"] = keyFile(t, older, current)
		s.files["/tool-1.0.0.tar.gz.asc"] = signWith(t, signer, "good")
		s.params["signature_key_fingerprint"] = NormalizeFingerprint(current.GetFingerprint())
		return s
	}

	t.Run("the named key is used, also from the cache", func(t *testing.T) {
		s := release(t, current)
		for i := 0; i < 2; i++ {
			if _, err := s.plan(); err != nil {
				t.Fatal(err)
			}
		}
		if n := s.requests["/key.asc"]; n != 1 {
			t.Errorf("the key file was fetched %d times, want 1", n)
		}
	})
	t.Run("a block of another kind is passed over, also from the cache", func(t *testing.T) {
		s := release(t, current)
		s.files["/key.asc"] = append(append(signWith(t, older, "note"), '\n'), armoredPublicKey(t, current)...)
		for i := 0; i < 2; i++ {
			if _, err := s.plan(); err != nil {
				t.Fatal(err)
			}
		}
		if n := s.requests["/key.asc"]; n != 1 {
			t.Errorf("the key file was fetched %d times, want 1", n)
		}
	})
	t.Run("the named key is found in a second block", func(t *testing.T) {
		s := release(t, current)
		s.files["/key.asc"] = append(append(armoredPublicKey(t, older), '\n'), armoredPublicKey(t, current)...)
		if _, err := s.plan(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a signature by the other key stops the plan", func(t *testing.T) {
		release(t, older).mustStop(t, "signature verification failed")
	})
	t.Run("a file without the named key stops the plan", func(t *testing.T) {
		s := release(t, current)
		s.files["/key.asc"] = keyFile(t, older, newTestKey(t))
		s.mustStop(t, "fingerprint mismatch")
	})
}

// withSigningSubkey returns a key that signs with a subkey, as many publishers'
// keys do.
func withSigningSubkey(t *testing.T) *crypto.Key {
	t.Helper()
	entity, err := openpgp.NewEntity("Test", "", "test@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := entity.AddSigningSubkey(nil); err != nil {
		t.Fatal(err)
	}
	signer, ok := entity.SigningKey(time.Now())
	if !ok || signer.PublicKey.KeyId == entity.PrimaryKey.KeyId {
		t.Fatal("the key doesn't sign with its subkey")
	}
	key, err := crypto.NewKeyFromEntity(entity)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestDownloadDecompose_SignatureBySubkey(t *testing.T) {
	named, other := withSigningSubkey(t), withSigningSubkey(t)
	release := func(t *testing.T, signer *crypto.Key) *signedRelease {
		s := newSignedRelease(t)
		s.files["/key.asc"] = keyFile(t, other, named)
		s.files["/tool-1.0.0.tar.gz.asc"] = signWith(t, signer, "good")
		s.params["signature_key_fingerprint"] = NormalizeFingerprint(named.GetFingerprint())
		return s
	}

	t.Run("a subkey of the named key counts, also from the cache", func(t *testing.T) {
		s := release(t, named)
		for i := 0; i < 2; i++ {
			if _, err := s.plan(); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("a subkey of another key in the file doesn't", func(t *testing.T) {
		release(t, other).mustStop(t, "signature verification failed")
	})
}

// A publisher adds a signing subkey after the key was cached.
func TestDownloadDecompose_KeyChangedSinceCached(t *testing.T) {
	// cachedBefore makes a plan with the key as it was, then signs the release
	// anew with the changed key.
	cachedBefore := func(t *testing.T, change func(*openpgp.Entity) error) *signedRelease {
		t.Helper()
		s := newSignedRelease(t)
		entity, err := openpgp.NewEntity("Test", "", "test@example.com", nil)
		if err != nil {
			t.Fatal(err)
		}
		key := func() *crypto.Key {
			key, err := crypto.NewKeyFromEntity(entity)
			if err != nil {
				t.Fatal(err)
			}
			return key
		}
		s.params["signature_key_fingerprint"] = NormalizeFingerprint(key().GetFingerprint())
		s.files["/key.asc"] = armoredPublicKey(t, key())
		s.files["/tool-1.0.0.tar.gz.asc"] = signWith(t, key(), "good")
		if _, err := s.plan(); err != nil {
			t.Fatal(err)
		}
		if err := change(entity); err != nil {
			t.Fatal(err)
		}
		s.files["/tool-1.0.0.tar.gz.asc"] = signWith(t, key(), "good")
		s.files["/key.asc"] = armoredPublicKey(t, key())
		return s
	}
	addSubkey := func(e *openpgp.Entity) error { return e.AddSigningSubkey(nil) }

	t.Run("a new subkey counts, and the new key is cached", func(t *testing.T) {
		s := cachedBefore(t, addSubkey)
		for i := 0; i < 2; i++ {
			if _, err := s.plan(); err != nil {
				t.Fatal(err)
			}
		}
		if n := s.requests["/key.asc"]; n != 2 {
			t.Errorf("the key was fetched %d times, want 2", n)
		}
	})
	// revokedSince caches the key as it was when it signed the good file, and
	// serves it revoked.
	revokedSince := func(t *testing.T) *signedRelease {
		s, signer := newSignedRelease(t), newTestKey(t)
		fingerprint := NormalizeFingerprint(signer.GetFingerprint())
		if err := NewPGPKeyCache(s.keyDir).saveToCache(fingerprint, string(armoredPublicKey(t, signer))); err != nil {
			t.Fatal(err)
		}
		s.params["signature_key_fingerprint"] = fingerprint
		s.files["/tool-1.0.0.tar.gz.asc"] = signWith(t, signer, "good")
		if err := signer.GetEntity().RevokeKey(packet.KeyCompromised, "", nil); err != nil {
			t.Fatal(err)
		}
		s.files["/key.asc"] = armoredPublicKey(t, signer)
		return s
	}
	t.Run("a revocation found with a wrong file is kept", func(t *testing.T) {
		s := revokedSince(t)
		s.files["/tool-1.0.0.tar.gz"] = []byte("evil")
		s.mustStop(t, "revoked")
		s.files["/tool-1.0.0.tar.gz"] = []byte("good")
		s.mustStop(t, "revoked")
	})
	t.Run("a revocation found with a wrong cached file counts for the new download", func(t *testing.T) {
		s := revokedSince(t)
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, []byte("evil"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.ctx.DownloadCache.Save(s.url+"/tool-1.0.0.tar.gz", file, ""); err != nil {
			t.Fatal(err)
		}
		s.files["/tool-1.0.0.tar.gz"] = []byte("good")
		s.mustStop(t, "revoked")
	})
	t.Run("a new key that can't be fetched stops the plan", func(t *testing.T) {
		s := cachedBefore(t, addSubkey)
		delete(s.files, "/key.asc")
		s.mustStop(t, "failed to fetch the key from "+s.url+"/key.asc")
	})
	t.Run("a wrong file stops the plan with the new key too", func(t *testing.T) {
		s := cachedBefore(t, func(*openpgp.Entity) error { return nil })
		s.files["/tool-1.0.0.tar.gz"] = []byte("evil")
		if err := os.RemoveAll(s.cacheDir); err != nil {
			t.Fatal(err)
		}
		s.mustStop(t, "signature verification failed")
	})
}

// The key's address serves an older copy than the cached one, which must not
// take back what the cached key says.
func TestDownloadDecompose_OlderKeyThanCached(t *testing.T) {
	tests := []struct {
		name   string
		change func(*openpgp.Entity) error
		first  string // why the first plan stops
		counts bool   // whether the signed file is accepted
	}{
		{"revoked key", func(e *openpgp.Entity) error {
			return e.RevokeKey(packet.KeyCompromised, "", nil)
		}, "revoked", false},
		{"revoked signing subkey", func(e *openpgp.Entity) error {
			for i := range e.Subkeys {
				if e.Subkeys[i].Sig.FlagSign {
					return e.RevokeSubkey(&e.Subkeys[i], packet.NoReason, "", nil)
				}
			}
			return errors.New("no signing subkey")
		}, "revoked", false},
		{"added signing subkey", func(e *openpgp.Entity) error {
			return e.AddSigningSubkey(nil)
		}, "signature verification failed", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			signer := withSigningSubkey(t)
			if tt.counts {
				// The added subkey has to be the one that signs.
				entity, err := openpgp.NewEntity("Test", "", "test@example.com", nil)
				if err != nil {
					t.Fatal(err)
				}
				if signer, err = crypto.NewKeyFromEntity(entity); err != nil {
					t.Fatal(err)
				}
			}
			older := armoredPublicKey(t, signer)
			signature := signWith(t, signer, "good")
			if err := tt.change(signer.GetEntity()); err != nil {
				t.Fatal(err)
			}
			if tt.counts {
				signature = signWith(t, signer, "good")
			}
			s := newSignedRelease(t)
			s.params["signature_key_fingerprint"] = NormalizeFingerprint(signer.GetFingerprint())
			s.files["/tool-1.0.0.tar.gz.asc"] = signature
			s.files["/key.asc"] = older
			current := string(armoredPublicKey(t, signer))
			if err := NewPGPKeyCache(s.keyDir).saveToCache(NormalizeFingerprint(signer.GetFingerprint()), current); err != nil {
				t.Fatal(err)
			}
			if tt.counts {
				s.files["/tool-1.0.0.tar.gz"] = []byte("evil")
			}
			s.mustStop(t, tt.first)
			s.files["/tool-1.0.0.tar.gz"] = []byte("good")
			if !tt.counts {
				s.mustStop(t, tt.first)
			} else if _, err := s.plan(); err != nil {
				t.Errorf("the signed file is refused after a wrong one: %v", err)
			}
		})
	}
}

// A new copy of the key that fits but lacks a revocation is refused, whatever
// part of the key was revoked.
func TestDownloadDecompose_NewKeyWithoutRevocation(t *testing.T) {
	revoke := map[string]func(*openpgp.Entity) error{
		"subkey": func(e *openpgp.Entity) error {
			return e.RevokeSubkey(&e.Subkeys[0], packet.KeyCompromised, "", nil)
		},
		"user ID": func(e *openpgp.Entity) error {
			for name, identity := range e.Identities {
				reason := packet.KeyCompromised
				revocation := *identity.SelfSignature
				revocation.SigType = packet.SigTypeCertificationRevocation
				revocation.RevocationReason = &reason
				if err := revocation.SignUserId(name, e.PrimaryKey, e.PrivateKey, nil); err != nil {
					return err
				}
				identity.Signatures = append(identity.Signatures, &revocation)
			}
			return nil
		},
	}
	for part, change := range revoke {
		t.Run(part, func(t *testing.T) {
			s := newSignedRelease(t)
			signer := newTestKey(t)
			fingerprint := NormalizeFingerprint(signer.GetFingerprint())
			plain := armoredPublicKey(t, signer)
			signature := signWith(t, signer, "good")
			if err := change(signer.GetEntity()); err != nil {
				t.Fatal(err)
			}
			if err := NewPGPKeyCache(s.keyDir).saveToCache(fingerprint, string(armoredPublicKey(t, signer))); err != nil {
				t.Fatal(err)
			}
			// The served copy fits the signature and has a subkey the cached
			// one doesn't know.
			served, err := crypto.NewKeyFromArmored(string(plain))
			if err != nil {
				t.Fatal(err)
			}
			if part == "subkey" {
				private, err := signer.Copy()
				if err != nil {
					t.Fatal(err)
				}
				entity := private.GetEntity()
				entity.Subkeys[0].Revocations = nil
				if err := entity.AddSigningSubkey(nil); err != nil {
					t.Fatal(err)
				}
				served, signature = private, signWith(t, private, "good")
			}
			s.params["signature_key_fingerprint"] = fingerprint
			s.files["/tool-1.0.0.tar.gz.asc"] = signature
			s.files["/key.asc"] = armoredPublicKey(t, served)
			s.mustStop(t, "lacks a revocation")
		})
	}
}

// Only a revocation of the key itself or of the subkey that signed matters, and
// one that names no reason counts as one for a compromised key.
func TestSignedByRevokedKey(t *testing.T) {
	signer := withSigningSubkey(t)
	signature := func() *crypto.PGPSignature {
		sig, err := crypto.NewPGPSignatureFromArmored(string(signWith(t, signer, "good")))
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}()
	entity := signer.GetEntity()
	for i := range entity.Subkeys {
		if !entity.Subkeys[i].Sig.FlagSign {
			if err := entity.RevokeSubkey(&entity.Subkeys[i], packet.KeyCompromised, "", nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	if signedByRevokedKey(signer, signature) {
		t.Error("a revoked subkey that didn't sign counts")
	}
	entity.Revocations = append(entity.Revocations, &packet.Signature{})
	if !signedByRevokedKey(signer, signature) {
		t.Error("a revocation without a reason doesn't count")
	}
}

func TestDownloadDecompose_RevokedKey(t *testing.T) {
	tests := []struct {
		name   string
		reason packet.ReasonForRevocation
		counts bool
	}{
		{"compromised", packet.KeyCompromised, false},
		{"no reason", packet.NoReason, false},
		{"replaced", packet.KeySuperseded, true},
		{"retired", packet.KeyRetired, true},
	}
	for _, subkey := range []bool{false, true} {
		for _, tt := range tests {
			t.Run(fmt.Sprintf("%s, subkey %v", tt.name, subkey), func(t *testing.T) {
				signer := withSigningSubkey(t)
				s := newSignedRelease(t)
				s.files["/tool-1.0.0.tar.gz.asc"] = signWith(t, signer, "good")
				s.params["signature_key_fingerprint"] = NormalizeFingerprint(signer.GetFingerprint())
				entity := signer.GetEntity()
				var err error
				if subkey {
					for i := range entity.Subkeys {
						if entity.Subkeys[i].Sig.FlagSign {
							err = entity.RevokeSubkey(&entity.Subkeys[i], tt.reason, "", nil)
						}
					}
				} else {
					err = entity.RevokeKey(tt.reason, "", nil)
				}
				if err != nil {
					t.Fatal(err)
				}
				s.files["/key.asc"] = armoredPublicKey(t, signer)
				if !tt.counts {
					s.mustStop(t, "signature verification failed")
				} else if _, err := s.plan(); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestDownloadDecompose_SignatureWithoutKeyCache(t *testing.T) {
	s := newSignedRelease(t)
	s.ctx.KeyCacheDir = ""
	if _, err := s.plan(); err != nil {
		t.Fatal(err)
	}
}
