// Package gate stands in front of MCPHub and lets a caller use the hub groups
// the tailnet policy gives its device at that moment. It keeps no state, so a
// right that ends stops the next call, also in a session that is already open.
package gate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"tailscale.com/client/tailscale/apitype"

	"github.com/kradalby/mcp-gate/authz"
)

// WhoIs identifies the device behind a tailnet address and its rights here.
type WhoIs func(ctx context.Context, remoteAddr string) (*apitype.WhoIsResponse, error)

// Outcomes, in the log and as a metric label.
const (
	forwarded = "forwarded"
	refused   = "refused" // closed group, the caller can ask for it
	denied    = "denied"
	unknown   = "unknown" // the caller or its rights could not be read
)

var (
	errNobody  = errors.New("caller not identified")
	errUpgrade = errors.New("unexpected protocol upgrade from hub")
)

// groupPath is matched against the escaped path: another spelling of a group,
// such as /mcp%2Fdev, is some other path and needs admin.
var groupPath = regexp.MustCompile(`^/mcp/([A-Za-z0-9_-]+)$`)

// Gate is the handler for the tailnet listener.
type Gate struct {
	whois     WhoIs
	proxy     *httputil.ReverseProxy
	log       *slog.Logger
	requests  *prometheus.CounterVec
	hubErrors *prometheus.CounterVec
}

// New returns a gate in front of hub.
func New(hub *url.URL, whois WhoIs, log *slog.Logger, reg prometheus.Registerer) *Gate {
	g := &Gate{
		whois: whois,
		log:   log,
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mcp_gate_requests_total",
			Help: "Requests by hub group and what the gate did with them.",
		}, []string{"group", "outcome"}),
		hubErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mcp_gate_hub_errors_total",
			Help: "Proxy failures before the hub starts to answer, excluding caller disconnects.",
		}, []string{"group"}),
	}
	reg.MustRegister(g.requests, g.hubErrors)

	g.hubErrors.WithLabelValues("")
	for _, outcome := range []string{forwarded, refused, denied, unknown} {
		g.requests.WithLabelValues("", outcome)
	}

	g.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			// Rewrite starts without the caller's X-Forwarded headers.
			pr.SetURL(hub)
			pr.SetXForwarded()
			pr.Out.Host = pr.In.Host
			// ReverseProxy restores these headers. An upgrade would skip all further rights checks.
			pr.Out.Header.Del("Upgrade")
			pr.Out.Header.Del("Connection")
		},
		ModifyResponse: func(resp *http.Response) error {
			// Returning an error makes ReverseProxy close the upgraded connection.
			if resp.StatusCode == http.StatusSwitchingProtocols {
				return errUpgrade
			}

			return nil
		},
		// No header timeout: a tool call may think for a long time. No added
		// gzip either, which would hold back a stream.
		Transport:     &http.Transport{DisableCompression: true, IdleConnTimeout: time.Minute},
		FlushInterval: -1,
		ErrorLog:      slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	return g
}

func (g *Gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.EscapedPath()
	if path == "/healthz" {
		_, _ = fmt.Fprintln(w, "ok")

		return
	}

	device, rights, err := g.identify(r)
	log := g.log.With("device", device)

	if err != nil {
		g.requests.WithLabelValues("", unknown).Inc()
		log.Error("refused, rights unknown", "remote", r.RemoteAddr, "err", err)
		forbid(w)

		return
	}

	var group string
	if m := groupPath.FindStringSubmatch(path); m != nil {
		group = m[1]
	}

	level, canAsk := rights.Level(group)
	groupLog := log.With("group", group)

	switch {
	case group != "" && rights.Open(group):
		// The policy decides by path alone, so nothing else may pick a target.
		r.URL.RawQuery = ""

		// An admin can put any name in the path. Only label explicit grants.
		if !rights.Granted(group) {
			group = ""
		}

		g.forward(w, r, groupLog, group)
	case rights.Admin():
		g.forward(w, r, groupLog, "")
	case group != "" && canAsk:
		g.closed(w, r, groupLog, group, level)
	default:
		g.requests.WithLabelValues("", denied).Inc()
		log.Warn(denied, "path", path[:min(len(path), 128)])
		forbid(w)
	}
}

func (g *Gate) identify(r *http.Request) (string, authz.Rights, error) {
	who, err := g.whois(r.Context(), r.RemoteAddr)
	if err != nil {
		return "", authz.Rights{}, fmt.Errorf("%w: %w", errNobody, err)
	}

	if who == nil || who.Node == nil {
		return "", authz.Rights{}, errNobody
	}

	rights, err := authz.Parse(who.CapMap)

	return strings.TrimSuffix(who.Node.Name, "."), rights, err
}

func (g *Gate) count(log *slog.Logger, group, outcome string) {
	g.requests.WithLabelValues(group, outcome).Inc()
	log.Info(outcome)
}

// forward lets a call or stream run for as long as the hub takes.
func (g *Gate) forward(w http.ResponseWriter, r *http.Request, log *slog.Logger, group string) {
	rc := http.NewResponseController(w)

	err := errors.Join(
		rc.SetWriteDeadline(time.Time{}),
		// Else the server closes the request body at the first byte of the
		// answer. The proxy may still be reading it, and then drops the hub.
		rc.EnableFullDuplex(),
	)
	if err != nil {
		log.Warn("long calls may be cut", "err", err)
	}

	proxy := *g.proxy
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		// A caller that hung up is not a hub failure.
		if r.Context().Err() == nil {
			g.hubErrors.WithLabelValues(group).Inc()
			log.Error("hub not reached", "err", err)
		}

		http.Error(w, "MCPHub is not reachable", http.StatusBadGateway)
	}

	out := &streamWriter{w, rc}
	g.count(log, group, forwarded)
	proxy.ServeHTTP(out, r)
	// net/http may still have buffered data or trailers to flush.
	out.arm()
}

type streamWriter struct {
	http.ResponseWriter

	rc *http.ResponseController
}

func (w *streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *streamWriter) arm() {
	_ = w.rc.SetWriteDeadline(time.Now().Add(5 * time.Minute))
}

func (w *streamWriter) clear() {
	_ = w.rc.SetWriteDeadline(time.Time{})
}

func (w *streamWriter) WriteHeader(status int) {
	w.arm()
	defer w.clear()

	w.ResponseWriter.WriteHeader(status)
}

func (w *streamWriter) Write(p []byte) (int, error) {
	w.arm()
	defer w.clear()

	return w.ResponseWriter.Write(p)
}

func (w *streamWriter) FlushError() error {
	w.arm()
	defer w.clear()

	return w.rc.Flush()
}

func forbid(w http.ResponseWriter) {
	http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
}
