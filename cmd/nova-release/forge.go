package main

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// forge is a JSON REST client for GitHub or Forgejo. The credential goes in the Authorization
// header only and never into an error.
type forge struct {
	http   *http.Client
	api    string // base, no trailing slash
	scheme string // "Bearer" (GitHub) or "token" (Forgejo)
	token  string
	github bool
}

// apiError is a reply outside 2xx: the method, path, status and the forge's own message.
type apiError struct {
	method, path string
	status       int
	msg          string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d %s", e.method, e.path, e.status, e.msg)
}

// call sends one request; a 2xx reply's body decodes into out when out is set. The status is
// returned with any error, so a caller can treat a 404 as an answer.
func (f *forge) call(method, path string, body, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, f.api+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "nova-release")
	req.Header.Set("Accept", "application/json")
	if f.github {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if f.token != "" {
		req.Header.Set("Authorization", f.scheme+" "+f.token)
	}
	resp, err := f.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, fmt.Errorf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("%s %s: reading the reply: %v", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var m struct{ Message string }
		_ = json.Unmarshal(data, &m) // ignored: a reply that is not JSON has no message to show
		return resp.StatusCode, &apiError{method, path, resp.StatusCode, oneLine(m.Message)}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: the reply is not the JSON expected: %v", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

func newGitHub(e *env, base, token string) *forge {
	return &forge{http: e.http, api: githubAPI(base), scheme: "Bearer", token: token, github: true}
}

func newForgejo(e *env, base, token string) *forge {
	return &forge{http: e.http, api: strings.TrimSuffix(base, "/") + "/api/v1", scheme: "token", token: token}
}

// appJWT is a GitHub App's RS256 JSON Web Token: issued a minute in the past for clock skew,
// valid nine minutes (GitHub accepts at most ten).
func appJWT(appID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	var iss any = appID
	if n, err := strconv.ParseInt(appID, 10, 64); err == nil {
		iss = n
	}
	enc := base64.RawURLEncoding
	head, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": iss})
	if err != nil {
		return "", err
	}
	signed := enc.EncodeToString(head) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signed + "." + enc.EncodeToString(sig), nil
}

// parseKey reads a GitHub App private key: PEM, PKCS #1 or PKCS #8 RSA.
func parseKey(data string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(data)) // ignored: the rest after the first block, not an error
	if block == nil {
		return nil, errors.New("it holds no PEM block")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("its PEM block is not an RSA private key")
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("its PEM block is not an RSA private key")
	}
	return rk, nil
}

// installationToken mints an installation token for one repository with the given permissions:
// the app's installation on the repository, then an access token narrowed to it.
func installationToken(e *env, base, appID string, key *rsa.PrivateKey, repo string, perms map[string]string) (string, error) {
	jwt, err := appJWT(appID, key, e.now())
	if err != nil {
		return "", err
	}
	gh := newGitHub(e, base, jwt)
	var inst struct{ ID int64 }
	if _, err := gh.call("GET", "/repos/"+repo+"/installation", nil, &inst); err != nil {
		return "", err
	}
	_, name, _ := strings.Cut(repo, "/")
	var tok struct{ Token string }
	body := map[string]any{"repositories": []string{name}, "permissions": perms}
	if _, err := gh.call("POST", fmt.Sprintf("/app/installations/%d/access_tokens", inst.ID), body, &tok); err != nil {
		return "", err
	}
	if tok.Token == "" {
		return "", errors.New("GitHub answered the token request with no token")
	}
	return tok.Token, nil
}

// forgejoRepo is the <owner>/<repo> of a gate URL: the last two parts of its path, without .git.
// ssh://host/a/b.git, git@host:a/b.git and file:///x/a/b.git all give a/b.
func forgejoRepo(gate string) (string, bool) {
	p := gate
	if u, err := url.Parse(gate); err == nil && u.Scheme != "" && u.Host+u.Path != "" {
		p = u.Path
	} else if _, after, ok := strings.Cut(gate, ":"); ok {
		p = after
	}
	parts := strings.Split(strings.Trim(strings.TrimSuffix(strings.TrimSuffix(p, "/"), ".git"), "/"), "/")
	if len(parts) < 2 {
		return "", false
	}
	r := parts[len(parts)-2] + "/" + parts[len(parts)-1]
	return r, validRepo(r)
}

// mentions reports whether text names word as a whole token: "@alice" not in "@alice2" or
// "bob@alice", "#12" not in "#123" (but in "example-org/widget#12").
func mentions(text, word string) bool {
	left := `(^|[^A-Za-z0-9_.-])`
	if strings.HasPrefix(word, "#") {
		left = ""
	}
	return regexp.MustCompile(left + regexp.QuoteMeta(word) + `($|[^A-Za-z0-9_-])`).MatchString(text)
}
