package gate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"

	"github.com/kradalby/mcp-gate/authz"
)

const (
	hermes   = `{"groups": ["dev"], "ask": {"elevated": ["picnic-write"], "critical": ["mail-write"]}}`
	critical = `{"groups": ["mail-write"]}`
	admin    = `{"admin": true}`
	call     = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"send","arguments":{"to":"SECRET"}}}`
	list     = `{"jsonrpc":"2.0","id":"a","method":"tools/list"}`
)

type seen struct {
	req  *http.Request
	body string
}

type fixture struct {
	gate   *Gate
	client *http.Client
	reg    *prometheus.Registry
	// caps are what the next WhoIs answers.
	caps []tailcfg.RawMessage
	log  strings.Builder
	hub  []seen
}

func newFixture(t *testing.T, caps ...tailcfg.RawMessage) *fixture {
	t.Helper()

	f := &fixture{caps: caps}

	f.start(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.hub = append(f.hub, seen{r, string(body)})
		_, _ = io.WriteString(w, "from hub")
	})

	return f
}

func (f *fixture) start(t *testing.T, handler http.HandlerFunc) {
	t.Helper()

	hub := httptest.NewTestServer(t, handler)
	u := &url.URL{Scheme: "http", Host: "hub.example"}

	f.reg = prometheus.NewRegistry()
	f.gate = New(u, func(context.Context, string) (*apitype.WhoIsResponse, error) {
		return &apitype.WhoIsResponse{
			Node:   &tailcfg.Node{Name: "hermes.example.ts.net."},
			CapMap: tailcfg.PeerCapMap{authz.Cap: f.caps},
		}, nil
	}, slog.New(slog.NewTextHandler(&f.log, nil)), f.reg)

	f.gate.proxy.Transport.(*http.Transport).DialContext = hub.Client().Transport.(*http.Transport).DialContext

	srv := httptest.NewTestServer(t, f.gate)
	srv.Config.ReadTimeout = time.Minute
	srv.Config.WriteTimeout = time.Minute
	f.client = srv.Client()
	f.client.Transport.(*http.Transport).DisableCompression = true
	f.client.Timeout = time.Hour
}

func (f *fixture) request(t *testing.T, method, path string, body io.Reader, header ...string) *http.Response {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, "http://gate.example"+path, body)
	require.NoError(t, err)

	for i := 0; i < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}

	resp, err := f.client.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	return resp
}

func (f *fixture) do(t *testing.T, method, path, body string, header ...string) (int, string) {
	t.Helper()

	resp := f.request(t, method, path, strings.NewReader(body), header...)
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return resp.StatusCode, string(out)
}

func TestWhoReachesWhat(t *testing.T) {
	for name, tc := range map[string]struct {
		caps []tailcfg.RawMessage
		path string
		want int
	}{
		"open group":            {[]tailcfg.RawMessage{hermes}, "/mcp/dev?sessionId=x", 200},
		"empty group":           {[]tailcfg.RawMessage{`{"groups":[""]}`}, "/api/servers", 403},
		"empty closed group":    {[]tailcfg.RawMessage{`{"ask":{"x":[""]}}`}, "/api/servers", 403},
		"group not named":       {[]tailcfg.RawMessage{hermes}, "/mcp/infra", 403},
		"group named by case":   {[]tailcfg.RawMessage{hermes}, "/mcp/Dev", 403},
		"hub route for all":     {[]tailcfg.RawMessage{hermes}, "/mcp", 403},
		"slash after group":     {[]tailcfg.RawMessage{hermes}, "/mcp/dev/", 403},
		"escaped slash":         {[]tailcfg.RawMessage{hermes}, "/mcp%2Fdev", 403},
		"escaped letter":        {[]tailcfg.RawMessage{hermes}, "/mcp/%64ev", 403},
		"dot segments":          {[]tailcfg.RawMessage{hermes}, "/mcp/dev/../infra", 403},
		"dashboard":             {[]tailcfg.RawMessage{hermes}, "/", 403},
		"hub API":               {[]tailcfg.RawMessage{hermes}, "/api/servers", 403},
		"no grant":              {nil, "/mcp/dev", 403},
		"malformed grant":       {[]tailcfg.RawMessage{hermes, `{"group": []}`}, "/mcp/dev", 403},
		"health needs no grant": {nil, "/healthz", 200},
		"admin group":           {[]tailcfg.RawMessage{admin}, "/mcp/infra?sessionId=x", 200},
		"admin dashboard":       {[]tailcfg.RawMessage{admin}, "/", 200},
		"admin before groups":   {[]tailcfg.RawMessage{admin, hermes}, "/", 200},
		"admin API":             {[]tailcfg.RawMessage{admin}, "/api/servers?x=1", 200},
		"approved closed group": {[]tailcfg.RawMessage{hermes, critical}, "/mcp/mail-write", 200},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, tc.caps...)
			got, _ := f.do(t, "POST", tc.path, call)
			require.Equal(t, tc.want, got)

			if name == "group not named" {
				require.InDelta(t, 1, testutil.ToFloat64(f.gate.requests.WithLabelValues("", denied)), 0)
			}

			if tc.want != 200 || tc.path == "/healthz" {
				require.Empty(t, f.hub)

				return
			}

			require.Len(t, f.hub, 1)
			req := f.hub[0].req
			require.Equal(t, "gate.example", req.Host)
			require.Empty(t, req.Header.Get("Accept-Encoding"))
			require.Equal(t, strings.TrimSuffix(tc.path, "?sessionId=x"), req.RequestURI)

			if f.hub[0].body != call {
				t.Fatalf("the hub got another body: %s", f.hub[0].body)
			}
		})
	}
}

func TestUnknownCallerIsRefused(t *testing.T) {
	for name, whois := range map[string]WhoIs{
		"error": func(context.Context, string) (*apitype.WhoIsResponse, error) {
			return nil, errors.New("no such peer")
		},
		"no node": func(context.Context, string) (*apitype.WhoIsResponse, error) {
			return &apitype.WhoIsResponse{}, nil
		},
		"malformed grant": nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, admin, `{"group":[]}`)
			if whois != nil {
				f.gate.whois = whois
			}

			got, _ := f.do(t, "POST", "/mcp/dev", call)
			require.Equal(t, 403, got)
			require.Empty(t, f.hub)
			require.InDelta(t, 1, testutil.ToFloat64(f.gate.requests.WithLabelValues("", unknown)), 0)
		})
	}
}

func TestAdminGroupLabels(t *testing.T) {
	f := newFixture(t, hermes, admin)
	requests := f.gate.requests
	before := testutil.CollectAndCount(requests)
	for _, group := range []string{"infra", "other", "mail-write"} {
		got, _ := f.do(t, "POST", "/mcp/"+group, call)
		require.Equal(t, 200, got)
		require.Contains(t, f.log.String(), "group="+group)
	}

	require.Equal(t, before, testutil.CollectAndCount(requests))
	require.InDelta(t, 3, testutil.ToFloat64(requests.WithLabelValues("", forwarded)), 0)
	f.do(t, "POST", "/mcp/dev", call)
	require.InDelta(t, 1, testutil.ToFloat64(requests.WithLabelValues("dev", forwarded)), 0)
}

func TestUnreachableHub(t *testing.T) {
	for group, label := range map[string]string{"dev": "dev", "mail-write": "mail-write", "other": ""} {
		t.Run(group, func(t *testing.T) {
			f := newFixture(t, hermes)
			if label == "" {
				f.caps = []tailcfg.RawMessage{admin}
			}

			forwards := f.gate.requests.WithLabelValues(label, forwarded)
			series := testutil.CollectAndCount(f.gate.requests)
			var before string
			var count float64
			f.gate.proxy.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
				before = f.log.String()
				count = testutil.ToFloat64(forwards)

				return nil, errors.New("hub down")
			}
			got, _ := f.do(t, "POST", "/mcp/"+group, list)
			require.Equal(t, 502, got)
			require.Contains(t, before, "msg=forwarded device=hermes.example.ts.net group="+group)
			require.InDelta(t, 1, count, 0)
			require.InDelta(t, 1, testutil.ToFloat64(forwards), 0)
			require.Equal(t, series, testutil.CollectAndCount(f.gate.requests))
			require.InDelta(t, 1, testutil.ToFloat64(f.gate.hubErrors.WithLabelValues(label)), 0)
			require.Regexp(t, "hub not reached.*device=hermes.example.ts.net.*group="+group, f.log.String())
		})
	}
}

func TestCallerCancellationIsNotAHubError(t *testing.T) {
	f := newFixture(t, hermes)
	series, err := testutil.GatherAndCount(f.reg, "mcp_gate_hub_errors_total")
	require.NoError(t, err)
	require.Equal(t, 1, series)
	require.Zero(t, testutil.ToFloat64(f.gate.hubErrors.WithLabelValues("")))
	require.Equal(t, 4, testutil.CollectAndCount(f.gate.requests))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f.gate.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/mcp/dev", nil))
	require.Equal(t, 1, testutil.CollectAndCount(f.gate.hubErrors))
	require.NotContains(t, f.log.String(), "hub not reached")
	require.InDelta(t, 1, testutil.ToFloat64(f.gate.requests.WithLabelValues("dev", forwarded)), 0)
}

func TestLongCallWarningNamesDevice(t *testing.T) {
	f := newFixture(t, hermes)
	f.gate.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/mcp/dev", nil))
	require.Contains(t, f.log.String(), `msg="long calls may be cut" device=hermes.example.ts.net`)
}

func TestClosedGroupStaysConnected(t *testing.T) {
	for name, body := range map[string]string{
		"initialize":   `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		"discover":     `{"jsonrpc":"2.0","id":1,"method":"server/discover"}`,
		"ping":         `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		"list":         list,
		"notification": `{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, hermes)
			got, out := f.do(t, "POST", "/mcp/picnic-write", body, "Content-Type", "text/plain")
			require.Equal(t, 200, got)
			require.Equal(t, "from hub", out)
			require.JSONEq(t, body, f.hub[0].body)
			require.Equal(t, "application/json", f.hub[0].req.Header.Get("Content-Type"))
		})
	}

	for _, method := range []string{"GET", "DELETE"} {
		f := newFixture(t, hermes)
		got, _ := f.do(t, method, "/mcp/picnic-write", call, "Mcp-Session-Id", "s1", "Content-Encoding", "gzip")
		require.Equal(t, 200, got)
		require.Empty(t, f.hub[0].body)
		require.Empty(t, f.hub[0].req.Header.Get("Content-Encoding"))
		require.Equal(t, "s1", f.hub[0].req.Header.Get("Mcp-Session-Id"))

		for _, bad := range []io.Reader{strings.NewReader(strings.Repeat("x", maxBody+1)), iotest.ErrReader(io.ErrUnexpectedEOF)} {
			w := httptest.NewRecorder()
			f.gate.ServeHTTP(w, httptest.NewRequest(method, "/mcp/picnic-write", bad))
			require.Equal(t, 400, w.Code)
			require.Len(t, f.hub, 1)
		}
	}
}

func TestClosedStreamEndsWithCaller(t *testing.T) {
	for _, method := range []string{"GET", "DELETE"} {
		synctest.Test(t, func(t *testing.T) {
			done := make(chan struct{})
			f := &fixture{caps: []tailcfg.RawMessage{hermes}}
			f.start(t, func(w http.ResponseWriter, r *http.Request) {
				_ = http.NewResponseController(w).Flush()
				select {
				case <-r.Context().Done():
					close(done)
				case <-t.Context().Done():
				}
			})

			resp := f.request(t, method, "/mcp/picnic-write", strings.NewReader(call))
			require.NoError(t, resp.Body.Close())
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatalf("%s still waiting after disconnect", method)
			}
		})
	}
}

func TestClosedGroupRefusesToolCalls(t *testing.T) {
	t.Run("other level is not open", func(t *testing.T) {
		f := newFixture(t, hermes, critical)
		got, out := f.do(t, "POST", "/mcp/picnic-write", call)
		require.Equal(t, 200, got)
		require.Empty(t, f.hub)
		require.Contains(t, out, "NOT RUN: picnic-write")
		require.Contains(t, out, `"isError":true`)
		require.InDelta(t, 1, testutil.ToFloat64(f.gate.requests.WithLabelValues("picnic-write", refused)), 0)
	})

	const want = "NOT RUN: mail-write is closed for this device.\n" +
		"Ask tsjit for \"critical\" with its tool request_access, and give your reason.\n" +
		"Then call this tool again."

	type answer struct {
		ID     int `json:"id"`
		Result struct {
			ResultType string `json:"resultType"`
			IsError    bool   `json:"isError"`
			Content    []struct{ Type, Text string }
		} `json:"result"`
	}

	for version, tc := range map[string]struct {
		header     []string
		resultType string
	}{
		"2025-06-18": {nil, ""},
		"2026-07-28": {[]string{"Mcp-Method", "tools/call", "Mcp-Name", "send"}, "complete"},
	} {
		t.Run(version, func(t *testing.T) {
			f := newFixture(t, hermes)
			got, out := f.do(t, "POST", "/mcp/mail-write", call, tc.header...)
			require.Equal(t, 200, got)
			require.Empty(t, f.hub)
			require.NotContains(t, f.log.String(), "SECRET")

			var a answer
			require.NoError(t, json.Unmarshal([]byte(out), &a))
			require.Equal(t, 7, a.ID)
			require.True(t, a.Result.IsError)
			require.Equal(t, tc.resultType, a.Result.ResultType)
			require.Equal(t, want, a.Result.Content[0].Text)
		})
	}
}

func TestClosedGroupRefusesTheRest(t *testing.T) {
	for name, tc := range map[string]struct {
		body   string
		header []string
		want   int
	}{
		"prompt":                {`{"jsonrpc":"2.0","id":1,"method":"prompts/get"}`, nil, 200},
		"resource":              {`{"jsonrpc":"2.0","id":1,"method":"resources/read"}`, nil, 200},
		"unknown method":        {`{"jsonrpc":"2.0","id":1,"method":"x"}`, nil, 200},
		"notification with id":  {`{"jsonrpc":"2.0","id":1,"method":"notifications/x"}`, nil, 200},
		"call without id":       {`{"jsonrpc":"2.0","method":"tools/call"}`, nil, 400},
		"call with null id":     {`{"jsonrpc":"2.0","id":null,"method":"tools/call"}`, nil, 400},
		"boolean id":            {`{"jsonrpc":"2.0","id":true,"method":"tools/list"}`, nil, 400},
		"object id":             {`{"jsonrpc":"2.0","id":{},"method":"tools/list"}`, nil, 400},
		"wrong version":         {`{"jsonrpc":"1.0","id":1,"method":"tools/list"}`, nil, 400},
		"batch":                 {`[` + list + `,` + call + `]`, nil, 400},
		"two methods":           {`{"jsonrpc":"2.0","id":1,"method":"tools/list","method":"tools/call"}`, nil, 400},
		"method in other case":  {`{"jsonrpc":"2.0","id":1,"method":"tools/list","Method":"tools/call"}`, nil, 400},
		"two values":            {list + call, nil, 400},
		"answer to the server":  {`{"jsonrpc":"2.0","id":1,"result":{}}`, nil, 400},
		"not JSON":              {`x`, nil, 400},
		"empty":                 {``, nil, 400},
		"compressed":            {list, []string{"Content-Encoding", "gzip"}, 400},
		"too large":             {`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":"` + strings.Repeat("a", maxBody) + `"}`, nil, 400},
		"method hidden in head": {call, []string{"Mcp-Method", "tools/list"}, 200},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, hermes)
			got, out := f.do(t, "POST", "/mcp/picnic-write", tc.body, tc.header...)
			require.Equal(t, tc.want, got)
			require.Empty(t, f.hub)

			if tc.body == call {
				require.Contains(t, out, "NOT RUN")

				return
			}

			var reply struct {
				JSONRPC    string
				ID, Result json.RawMessage
				Error      *rpcError
			}
			require.NoError(t, json.Unmarshal([]byte(out), &reply))
			require.Equal(t, "2.0", reply.JSONRPC)
			require.Nil(t, reply.Result)
			require.NotNil(t, reply.Error)
			require.Equal(t, -32600, reply.Error.Code)
			if tc.want == 400 {
				require.Equal(t, "null", string(reply.ID))
			} else {
				require.Equal(t, "1", string(reply.ID))
			}
		})
	}

	f := newFixture(t, hermes)
	got, _ := f.do(t, "PUT", "/mcp/picnic-write", list)
	require.Equal(t, 400, got)
	require.Empty(t, f.hub)
}

func TestHubGetsTheCheckedMethod(t *testing.T) {
	f := newFixture(t, hermes)
	f.do(t, "POST", "/mcp/picnic-write?group=dev", list, "Mcp-Method", "tools/call", "Mcp-Name", "send")
	require.Equal(t, "tools/list", f.hub[0].req.Header.Get("Mcp-Method"))
	require.Empty(t, f.hub[0].req.Header.Get("Mcp-Name"))
	require.Empty(t, f.hub[0].req.URL.RawQuery)
}

func TestHubGetsNoCallerMethod(t *testing.T) {
	f := newFixture(t, hermes)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://gate.example/mcp/picnic-write", strings.NewReader(list))
	require.NoError(t, err)
	req.Header["Mcp-Method"] = []string{"", "tools/call"}
	req.ContentLength = -1
	req.Trailer = http.Header{"Mcp-Method": {"tools/call"}}

	resp, err := f.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Len(t, f.hub, 1)
	got := f.hub[0].req
	require.Empty(t, got.Header.Values("Mcp-Method"))
	require.Empty(t, got.Trailer)
	require.Empty(t, got.TransferEncoding)
}

func TestHubDoesNotGetForgedForwarding(t *testing.T) {
	f := newFixture(t, hermes)
	f.do(t, "POST", "/mcp/dev", call, "X-Forwarded-For", "10.0.0.1", "X-Forwarded-Host", "evil.example")
	require.Equal(t, "192.0.2.1", f.hub[0].req.Header.Get("X-Forwarded-For"))
	require.NotContains(t, f.hub[0].req.Header.Get("X-Forwarded-Host"), "evil")
}

func TestNoProtocolUpgrade(t *testing.T) {
	for _, group := range []string{"dev", "picnic-write"} {
		synctest.Test(t, func(t *testing.T) {
			f := &fixture{caps: []tailcfg.RawMessage{hermes}}
			var headers http.Header
			closed := false
			f.start(t, func(w http.ResponseWriter, r *http.Request) {
				headers = r.Header
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Connection", "Upgrade")
				w.Header().Set("Upgrade", "test")
				w.WriteHeader(http.StatusSwitchingProtocols)
				_ = http.NewResponseController(w).Flush()
				select {
				case <-r.Context().Done():
					closed = true
				case <-t.Context().Done():
				}
			})

			resp := f.request(t, "POST", "/mcp/"+group, strings.NewReader(list), "Connection", "Upgrade", "Upgrade", "test")
			require.Equal(t, http.StatusBadGateway, resp.StatusCode)
			require.Empty(t, headers.Get("Upgrade"))
			require.Empty(t, headers.Get("Connection"))
			synctest.Wait()
			require.True(t, closed, group)
		})
	}
}

func TestApprovalOpensAndClosesARunningSession(t *testing.T) {
	f := &fixture{caps: []tailcfg.RawMessage{hermes}}
	var session string
	f.start(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.hub = append(f.hub, seen{r, string(body)})
		if session == "" {
			session = "hub-session"
			w.Header().Set("Mcp-Session-Id", session)
		} else if r.Header.Get("Mcp-Session-Id") != session {
			http.Error(w, "unknown session", http.StatusNotFound)

			return
		}

		_, _ = io.WriteString(w, "from hub")
	})

	const path = "/mcp/mail-write"
	resp := f.request(t, "POST", path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	id := resp.Header.Get("Mcp-Session-Id")
	require.NotEmpty(t, id)
	send := func() string {
		_, out := f.do(t, "POST", path, call, "Mcp-Session-Id", id)

		return out
	}

	require.Contains(t, send(), "NOT RUN")

	f.caps = []tailcfg.RawMessage{hermes, critical}
	require.Equal(t, "from hub", send())

	f.caps = []tailcfg.RawMessage{hermes}
	require.Contains(t, send(), "NOT RUN")
	require.Len(t, f.hub, 2)
}

func TestStalledUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, hermes)
		conn, err := f.client.Transport.(*http.Transport).DialContext(t.Context(), "tcp", "gate.example:80")
		require.NoError(t, err)
		defer conn.Close()

		require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Minute)))
		_, err = io.WriteString(conn, "POST /mcp/dev HTTP/1.1\r\nHost: gate.example\r\nContent-Length: 2\r\n\r\nx")
		require.NoError(t, err)
		_, err = io.ReadAll(conn)
		require.NoError(t, err)
	})
}

// The server the gate runs in cuts every answer after a fixed time.
func TestLongCallOutlivesServerTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		f := &fixture{caps: []tailcfg.RawMessage{hermes}}
		f.start(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-time.After(10 * time.Minute)
			w.Header().Set("Content-Length", "9")
			_, _ = io.WriteString(w, "start ")
			_ = http.NewResponseController(w).Flush()

			select {
			case <-release:
			case <-r.Context().Done():
				return
			}

			_, _ = io.WriteString(w, "end")
		})

		resp := f.request(t, "POST", "/mcp/dev", strings.NewReader(call))
		first := make([]byte, 6)
		_, err := io.ReadFull(resp.Body, first)
		require.NoError(t, err)
		require.Equal(t, "start ", string(first))
		<-time.After(10 * time.Minute)
		close(release)
		last, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, "end", string(last))
	})
}

func TestHubAnswersDuringUpload(t *testing.T) {
	f := &fixture{caps: []tailcfg.RawMessage{hermes}}
	f.start(t, func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.EnableFullDuplex()
		_, _ = io.WriteString(w, "go")
		_ = rc.Flush()
		_, _ = io.Copy(w, r.Body)
	})

	body, send := net.Pipe()
	defer send.Close()
	require.NoError(t, body.SetReadDeadline(time.Now().Add(2*time.Second)))
	resp := f.request(t, "POST", "/mcp/dev", body)
	first := make([]byte, 2)
	_, err := io.ReadFull(resp.Body, first)
	require.NoError(t, err)
	require.Equal(t, "go", string(first))
	_, err = io.WriteString(send, "rest")
	require.NoError(t, err)
	require.NoError(t, send.Close())
	last, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, "rest", string(last))
}

type deadlineWriter struct {
	*httptest.ResponseRecorder

	deadline  time.Time
	unbounded []string
}

func (w *deadlineWriter) SetWriteDeadline(d time.Time) error {
	if !w.deadline.IsZero() && !d.IsZero() {
		w.unbounded = append(w.unbounded, "previous deadline still active")
	}
	w.deadline = d

	return nil
}

func (w *deadlineWriter) check(op string) {
	if !w.deadline.After(time.Now()) {
		w.unbounded = append(w.unbounded, op)
	}
}

func (w *deadlineWriter) Write(b []byte) (int, error) {
	w.check("write")

	return w.ResponseRecorder.Write(b)
}

func (w *deadlineWriter) WriteHeader(status int) {
	w.check("header")
	w.ResponseRecorder.WriteHeader(status)
}

func (w *deadlineWriter) Flush() {
	w.check("flush")
	w.ResponseRecorder.Flush()
}

func TestEachWriteAndFlushHasAFreshDeadline(t *testing.T) {
	f := newFixture(t, hermes)
	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder(), deadline: time.Now()}
	f.gate.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/mcp/dev", nil))
	require.True(t, w.deadline.After(time.Now()))
	require.Equal(t, "from hub", w.Body.String())
	require.True(t, w.Flushed)
	require.Empty(t, w.unbounded)
}
