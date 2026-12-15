//go:build clie2e

// SPDX-License-Identifier: AGPL-3.0-or-later

package clie2e

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/vineethkrishnan/vaultctl/internal/application/clientcrypto"
	"github.com/vineethkrishnan/vaultctl/internal/domain/user"
)

type account struct {
	Email    string
	Password string
}

var accountCounter int

// registerAccount creates an account and its personal vault exactly as
// web/src/routes/register.tsx does, so the CLI decrypts what a real user has.
func registerAccount(t *testing.T, srv *server) account {
	t.Helper()
	accountCounter++
	acct := account{
		Email:    fmt.Sprintf("clie2e-%s-%d@example.test", strings.ToLower(strings.ReplaceAll(t.Name(), "/", "-")), accountCounter),
		Password: "correct horse battery staple 42!",
	}

	salt := randomBytes(t, 16)
	params := user.DefaultKDFParams()
	derived, err := clientcrypto.DeriveKeys(acct.Password, salt, params)
	if err != nil {
		t.Fatalf("derive keys: %v", err)
	}
	rsaPair, err := clientcrypto.GenerateRSAKeyPair()
	if err != nil {
		t.Fatalf("rsa keypair: %v", err)
	}
	identity, err := clientcrypto.GenerateEd25519KeyPair()
	if err != nil {
		t.Fatalf("ed25519 keypair: %v", err)
	}
	encryptedPrivateKey, err := clientcrypto.Encrypt(derived.StretchedKey, rsaPair.PrivateKeyPKCS8, nil)
	if err != nil {
		t.Fatalf("encrypt rsa private key: %v", err)
	}
	encryptedIdentityKey, err := clientcrypto.Encrypt(derived.StretchedKey, identity.PrivateKeyPKCS8, nil)
	if err != nil {
		t.Fatalf("encrypt identity private key: %v", err)
	}
	wrappedVaultKey, err := clientcrypto.AESKeyWrap(derived.StretchedKey, randomBytes(t, 32))
	if err != nil {
		t.Fatalf("wrap vault key: %v", err)
	}
	wrappedVaultKeyBytes := wrappedVaultKey.Bytes()

	postJSON(t, srv.URL+"/api/v1/auth/register", "", map[string]any{
		"email":                       acct.Email,
		"name":                        "CLI e2e",
		"authHash":                    b64(derived.AuthHash),
		"salt":                        b64(salt),
		"masterPasswordPreflight":     acct.Password,
		"kdfIterations":               params.Iterations,
		"kdfMemoryKB":                 params.MemoryKB,
		"kdfParallelism":              params.Parallelism,
		"encryptedPrivateKey":         b64(encryptedPrivateKey.Bytes()),
		"encryptedIdentityPrivateKey": b64(encryptedIdentityKey.Bytes()),
		"publicKey":                   b64(rsaPair.PublicKeySPKI),
		"publicKeySignature":          b64(clientcrypto.Sign(identity.PrivateKey, rsaPair.PublicKeySPKI)),
		"identityPublicKey":           b64(identity.PublicKey),
	}, http.StatusCreated, nil)

	var login struct {
		AccessToken string `json:"accessToken"`
	}
	postJSON(t, srv.URL+"/api/v1/auth/login", "", map[string]any{
		"email":      acct.Email,
		"authHash":   b64(derived.AuthHash),
		"deviceName": "clie2e-register",
	}, http.StatusOK, &login)

	postJSON(t, srv.URL+"/api/v1/vaults", login.AccessToken, map[string]any{
		"name":              "Personal Vault",
		"type":              "personal",
		"encryptedVaultKey": b64(wrappedVaultKeyBytes),
		"wrapSignature":     b64(clientcrypto.Sign(identity.PrivateKey, wrappedVaultKeyBytes)),
	}, http.StatusCreated, nil)
	return acct
}

func postJSON(t *testing.T, url, bearer string, body any, wantStatus int, out any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	request, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer func() { _ = response.Body.Close() }()
	responseBody, _ := io.ReadAll(response.Body)
	if response.StatusCode != wantStatus {
		t.Fatalf("POST %s: status %d, want %d: %s", url, response.StatusCode, wantStatus, responseBody)
	}
	if out != nil {
		if err := json.Unmarshal(responseBody, out); err != nil {
			t.Fatalf("decode %s: %v", url, err)
		}
	}
}

func randomBytes(t *testing.T, size int) []byte {
	t.Helper()
	buffer := make([]byte, size)
	if _, err := rand.Read(buffer); err != nil {
		t.Fatalf("random: %v", err)
	}
	return buffer
}

func b64(raw []byte) string { return base64.StdEncoding.EncodeToString(raw) }
