package connections

// The login methods: each turns what the person typed into the headers the
// adapter sends, and names the secrets an error text must not show.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

// Methods are the ways to log in:
//
//	none    no login, such as a local server
//	bearer  a typed key, sent as Authorization: Bearer KEY
//	header  a typed key, sent in the header the definition names
//	basic   a typed user and password, sent as Authorization: Basic
//	token   a typed key ID and secret (and a user and password, if the
//	        endpoint wants them) traded at the definition's token URL, a
//	        standard OAuth 2.0 token request, for a token that expires
//	env     a key in an environment variable of this process, read by the adapter at each request
//	file    a key in a file, read by the adapter at each request
var Methods = []string{"none", "bearer", "header", "basic", "token", "env", "file"}

// Field is a value a person types to log in.
type Field struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Secret   bool   `json:"secret,omitempty"` // typed into a password box
	Optional bool   `json:"optional,omitempty"`
}

// typed holds the fields of the methods that need a login typed.
var typed = map[string][]Field{
	"bearer": {{Name: "key", Label: "Key", Secret: true}},
	"header": {{Name: "key", Label: "Key", Secret: true}},
	"basic":  {{Name: "user", Label: "User name"}, {Name: "password", Label: "Password", Secret: true}},
	"token": {{Name: "id", Label: "Key ID"}, {Name: "secret", Label: "Key secret", Secret: true},
		{Name: "user", Label: "User name", Optional: true}, {Name: "password", Label: "Password", Secret: true, Optional: true}},
}

// Fields gives what a method's login asks for; none for none, env and file.
func Fields(method string) []Field { return typed[method] }

// login makes a credential from what was typed.
func (c *Connections) login(ctx context.Context, d Def, v map[string]string) (*cred, error) {
	fields := typed[d.Method]
	if fields == nil {
		return nil, fmt.Errorf("the method %s takes no typed login", d.Method)
	}
	cr := &cred{headers: http.Header{}}
	for _, f := range fields {
		s := v[f.Name]
		if f.Name != "password" && f.Name != "secret" {
			s = strings.TrimSpace(s)
		}
		switch {
		case s == "" && !f.Optional:
			return nil, fmt.Errorf("enter the %s", strings.ToLower(f.Label))
		case len(s) > 8192 || strings.IndexFunc(s, unicode.IsControl) >= 0:
			return nil, fmt.Errorf("the %s is one line of at most 8192 bytes", strings.ToLower(f.Label))
		}
		if v[f.Name] = s; f.Secret || f.Name == "id" {
			cr.secrets = append(cr.secrets, s)
		}
	}
	switch d.Method {
	case "bearer":
		cr.headers.Set("Authorization", "Bearer "+v["key"])
	case "header":
		cr.headers.Set(d.Header, v["key"])
	case "basic":
		cr.headers.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(v["user"]+":"+v["password"])))
	case "token":
		tok, until, err := c.exchange(ctx, d, v)
		if err != nil {
			return nil, scrub(err, cr.secrets)
		}
		cr.headers.Set("Authorization", "Bearer "+tok)
		cr.expires = until
	}
	for _, vs := range cr.headers {
		for _, s := range vs {
			cr.secrets = append(cr.secrets, s)
			cr.secrets = append(cr.secrets, strings.Fields(s)...)
		}
	}
	return cr, nil
}

// exchange trades a key ID and secret, and a user's password if one was
// typed, for a token: a standard OAuth 2.0 token request.
func (c *Connections) exchange(ctx context.Context, d Def, v map[string]string) (string, time.Time, error) {
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {v["id"]}, "client_secret": {v["secret"]}}
	if v["password"] != "" {
		form.Set("grant_type", "password")
		form.Set("password", v["password"])
		if v["user"] != "" {
			form.Set("username", v["user"])
		}
	}
	if d.Scope != "" {
		form.Set("scope", d.Scope)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Token, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	asked := time.Now()
	resp, err := c.o.Client.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("the token request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("the token request failed: %w", err)
	}
	var a struct {
		Token   string      `json:"access_token"`
		Expires json.Number `json:"expires_in"` // some servers send a string
		Error   string      `json:"error"`
		Desc    string      `json:"error_description"`
	}
	jsonErr := json.Unmarshal(body, &a)
	switch {
	case a.Error != "":
		return "", time.Time{}, fmt.Errorf("the login was refused: %.300s", strings.TrimSpace(a.Error+" "+a.Desc))
	case resp.StatusCode != http.StatusOK:
		return "", time.Time{}, fmt.Errorf("the login was refused: the token URL answered %s", resp.Status)
	case jsonErr != nil:
		return "", time.Time{}, errors.New("the token answer is not JSON")
	case a.Token == "" || strings.IndexFunc(a.Token, unicode.IsControl) >= 0:
		return "", time.Time{}, errors.New("the token answer holds no usable access_token")
	}
	var until time.Time
	if s, err := a.Expires.Float64(); err == nil && s > 0 {
		until = asked.Add(time.Duration(s * float64(time.Second)))
	}
	return a.Token, until, nil
}
