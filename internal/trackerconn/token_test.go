package trackerconn

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/tracker"
)

func TestExchange(t *testing.T) { // M19, D232: form or JSON, 4xx rejects, else fails
	for _, tt := range []struct {
		name     string
		json     bool
		answer   func(w http.ResponseWriter)
		wantErr  string
		rejected bool
		access   string
		refresh  string
		expires  bool
	}{
		{name: "form", answer: func(w http.ResponseWriter) { writeToken(w, "a", "r", 60) }, access: "a", refresh: "r", expires: true},
		{name: "json", json: true, answer: func(w http.ResponseWriter) { writeToken(w, "a", "", 0) }, access: "a"},
		{name: "rejected", answer: func(w http.ResponseWriter) {
			http.Error(w, `{"error":"invalid_grant","error_description":"expired"}`, http.StatusBadRequest)
		}, rejected: true, wantErr: "invalid_grant"},
		{name: "unauthorized without a body", answer: func(w http.ResponseWriter) { http.Error(w, "no", http.StatusUnauthorized) }, rejected: true, wantErr: "401"},
		{name: "server error", answer: func(w http.ResponseWriter) { http.Error(w, "oops", http.StatusInternalServerError) }, wantErr: "500"},
		{name: "no access token", answer: func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"token_type":"Bearer"}`)) }, wantErr: "no access token"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got url.Values
			r := newRig(t, tracker.KindLinear, tt.json, func(form url.Values, w http.ResponseWriter) {
				got = form
				tt.answer(w)
			})
			tok, err := r.svc.exchange(t.Context(), r.conn.OAuth(), url.Values{"grant_type": {"authorization_code"}, "code": {"c"}})
			if got.Get("code") != "c" || (got.Get("_json") == "1") != tt.json {
				t.Errorf("request = %v (json %v)", got, tt.json)
			}
			if tt.wantErr != "" {
				var rej *RejectedError
				if err == nil || !contains(err.Error(), tt.wantErr) || errors.As(err, &rej) != tt.rejected {
					t.Fatalf("err = %v (rejected %v), want %q rejected=%v", err, errors.As(err, &rej), tt.wantErr, tt.rejected)
				}
				return
			}
			if err != nil || tok.Access != tt.access || tok.Refresh != tt.refresh {
				t.Fatalf("token = %+v, %v", tok, err)
			}
			if tt.expires && !tok.Expiry.Equal(r.now.Add(60*time.Second)) || !tt.expires && !tok.Expiry.IsZero() {
				t.Errorf("expiry = %v", tok.Expiry)
			}
		})
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
