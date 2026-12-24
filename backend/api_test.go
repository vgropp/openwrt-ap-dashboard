package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Without a token the second listener must not offer anything that changes state.
func TestReadOnlyRouter(t *testing.T) {
	r := clientRouter("")
	cases := []struct {
		method, path string
		want         int
	}{
		{"GET", "/api/clients", http.StatusOK},
		{"POST", "/api/clients", http.StatusMethodNotAllowed},
		{"POST", "/api/clients/aa:bb:cc:dd:ee:ff/disconnect", http.StatusNotFound},
		{"GET", "/ws/clients", http.StatusNotFound},
		{"GET", "/", http.StatusNotFound},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != c.want {
			t.Errorf("%s %s: got %d, want %d", c.method, c.path, rec.Code, c.want)
		}
	}
}

func TestDisconnectNeedsToken(t *testing.T) {
	const token = "0123456789abcdef"
	r := clientRouter(token)
	cases := []struct {
		name, header string
		want         int
	}{
		{"no header", "", http.StatusUnauthorized},
		{"empty token", "Bearer ", http.StatusUnauthorized},
		{"wrong token", "Bearer 0123456789abcdeX", http.StatusUnauthorized},
		{"wrong scheme", "Basic " + token, http.StatusUnauthorized},
		// the token is accepted, the client just does not exist
		{"right token", "Bearer " + token, http.StatusNotFound},
	}
	for _, c := range cases {
		req := httptest.NewRequest("POST", "/api/clients/00:00:5e:00:53:01/disconnect", nil)
		if c.header != "" {
			req.Header.Set("Authorization", c.header)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, rec.Code, c.want)
		}
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("GET", "/api/clients", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("list without token: got %d", rec.Code)
	}
}

func TestAPIToken(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const token = "0123456789abcdef"
	cases := []struct {
		name, value, file, want string
		fails                   bool
	}{
		{name: "unset"},
		{name: "value", value: token, want: token},
		{name: "file", file: write("good", token+"\n"), want: token},
		{name: "both", value: token, file: write("both", token), fails: true},
		{name: "short", value: "short", fails: true},
		{name: "empty file", file: write("empty", "\n"), fails: true},
		{name: "missing file", file: filepath.Join(dir, "missing"), fails: true},
	}
	for _, c := range cases {
		env := map[string]string{"BACKEND_API_TOKEN": c.value, "BACKEND_API_TOKEN_FILE": c.file}
		got, err := apiToken(func(k string) string { return env[k] })
		if got != c.want || (err != nil) != c.fails {
			t.Errorf("%s: got %q, %v", c.name, got, err)
		}
	}
}

// fakeAccessPoint answers ubus. The dashboard logs in on port 80, so its requests get
// here through the transport.
func fakeAccessPoint(t *testing.T, status int, calls *[]string) {
	t.Helper()
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = roundTripper(func(r *http.Request) (*http.Response, error) {
		var call ubusCall
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			return nil, err
		}
		answer := fmt.Sprintf(`{"result":[%d]}`, status)
		if call.Params[1] == "session" {
			answer = `{"result":[0,{"ubus_rpc_session":"s","timeout":300}]}`
		} else {
			params, _ := json.Marshal(call.Params[1:])
			*calls = append(*calls, string(params))
		}
		rec := httptest.NewRecorder()
		rec.WriteString(answer)
		return rec.Result(), nil
	})
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDisconnectReportsWhatTheAccessPointSays(t *testing.T) {
	const token, mac = "0123456789abcdef", "00:00:5E:00:53:01"
	stationMap["ap"] = &StationConfig{ID: "ap", Host: "192.0.2.1", Port: 80}
	t.Cleanup(func() { delete(stationMap, "ap"); store.Delete(mac) })
	for status, want := range map[int]int{0: http.StatusNoContent, 6: http.StatusBadGateway} {
		var calls []string
		fakeAccessPoint(t, status, &calls)
		store.Upsert(Client{Mac: mac, StationID: "ap", Iface: "home"})
		req := httptest.NewRequest("POST", "/api/clients/"+mac+"/disconnect", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		clientRouter(token).ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("ubus status %d: got %d, want %d", status, rec.Code, want)
		}
		if len(calls) != 1 || !strings.Contains(calls[0], `"hostapd.home","del_client"`) || !strings.Contains(calls[0], mac) {
			t.Errorf("calls %q", calls)
		}
		if _, listed := store.Get(mac); listed != (status != 0) {
			t.Errorf("ubus status %d: still listed %v", status, listed)
		}
	}
}
