package trackerconn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/tracker"
)

// HTTPDoer sends an HTTP request.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

var defaultHTTP = &http.Client{Timeout: 15 * time.Second}

// maxTokenResponse bounds a token response.
const maxTokenResponse = 1 << 20

// RejectedError is a token request the tracker answered with a 4xx: the code
// or the refresh token is no longer good.
type RejectedError struct {
	Status      int
	Code        string
	Description string
}

func (e *RejectedError) Error() string {
	msg := fmt.Sprintf("token endpoint answered %d", e.Status)
	if e.Code != "" {
		msg += ": " + e.Code
	}
	if e.Description != "" {
		msg += " (" + e.Description + ")"
	}
	return msg
}

// exchange posts form to the kind's token endpoint, as a form or as JSON where
// the tracker wants it (Atlassian), and reads the token pair.
func (s *Service) exchange(ctx context.Context, o tracker.OAuth, form url.Values) (tracker.Token, error) {
	var body io.Reader
	contentType := "application/x-www-form-urlencoded"
	if o.TokenJSON {
		m := make(map[string]string, len(form))
		for k := range form {
			m[k] = form.Get(k)
		}
		raw, err := json.Marshal(m)
		if err != nil {
			return tracker.Token{}, fmt.Errorf("trackerconn: token request: %w", err)
		}
		body, contentType = bytes.NewReader(raw), "application/json"
	} else {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.TokenURL, body)
	if err != nil {
		return tracker.Token{}, fmt.Errorf("trackerconn: token request: %w", err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	var doer HTTPDoer = defaultHTTP
	if s.HTTP != nil {
		doer = s.HTTP
	}
	resp, err := doer.Do(req)
	if err != nil {
		return tracker.Token{}, fmt.Errorf("trackerconn: token request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponse))
	if err != nil {
		return tracker.Token{}, fmt.Errorf("trackerconn: read token response: %w", err)
	}
	var out struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		ExpiresIn    float64 `json:"expires_in"`
		Error        string  `json:"error"`
		Description  string  `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &out)
	switch {
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return tracker.Token{}, &RejectedError{Status: resp.StatusCode, Code: out.Error, Description: out.Description}
	case resp.StatusCode >= 300:
		return tracker.Token{}, fmt.Errorf("trackerconn: token endpoint answered %d", resp.StatusCode)
	case out.AccessToken == "":
		return tracker.Token{}, errors.New("trackerconn: token endpoint returned no access token")
	}
	tok := tracker.Token{Access: out.AccessToken, Refresh: out.RefreshToken}
	if out.ExpiresIn > 0 {
		tok.Expiry = s.now().Add(time.Duration(out.ExpiresIn * float64(time.Second)))
	}
	return tok, nil
}
