package connproxy

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/obs/metrics"
)

// Metrics are the proxy's series (proposal §14, docs/ops/OBSERVABILITY.md
// "Connector proxy"). Labels are outcomes, routes and kinds: never a
// connector's name, a path or an id. A nil *Metrics records nothing.
type Metrics struct {
	reg       *metrics.Metrics
	requests  *prometheus.CounterVec
	bytes     *prometheus.CounterVec
	discover  prometheus.Counter
	refused   prometheus.Counter
	manage    *prometheus.CounterVec
	mints     *prometheus.CounterVec
	revokes   *prometheus.CounterVec
	sweeps    *prometheus.CounterVec
	keyEvents *prometheus.CounterVec
	stateAge  prometheus.GaugeFunc
}

// NewMetrics registers the proxy's series. age reports the api lists'
// age in seconds (Lists.Age), -1 before the first pull.
func NewMetrics(age func() float64) *Metrics {
	m := &Metrics{reg: metrics.New(obs.ComponentConnectorProxy)}
	m.requests = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_connector_proxy_requests_total",
		Help: "Relayed requests by outcome (allowed, stale, bad_seal, bad_mac, revoked, expired, wrong_guest, upstream_401, ...)."}, []string{"result"})
	m.bytes = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_connector_proxy_bytes_total",
		Help: "Relayed bytes: out is what guests sent to providers, in what providers answered."}, []string{"direction"})
	m.discover = prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_connector_proxy_discovery_total",
		Help: "Requests to an OAuth discovery or registration path, answered 404 here (DECISIONS I-1850)."})
	m.refused = prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_connector_proxy_forbidden_total",
		Help: "Requests from a certificate that may not use the route."})
	m.manage = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_connector_proxy_manage_total",
		Help: "Management calls by route and result."}, []string{"route", "result"})
	m.mints = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_connector_proxy_mints_total", Help: "Provider children minted."}, []string{"kind"})
	m.revokes = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_connector_proxy_revokes_total", Help: "Provider children revoked."}, []string{"kind"})
	m.sweeps = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_connector_proxy_sweeps_total", Help: "Sweeps of a provider's repose children."}, []string{"kind"})
	m.keyEvents = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_connector_proxy_key_events_total",
		Help: "Key events by kind: unwrapped (one per key at start), created (first start), rotated."}, []string{"kind"})
	m.stateAge = prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "repose_connector_proxy_state_age_seconds",
		Help: "Age of the proxy's copy of the api's revocation and placement lists; relayed requests stop at 30."}, age)
	m.reg.MustRegister(m.requests, m.bytes, m.discover, m.refused, m.manage, m.mints, m.revokes, m.sweeps, m.keyEvents, m.stateAge)
	return m
}

// Handler serves /metrics.
func (m *Metrics) Handler() http.Handler { return m.reg.Handler() }

func (m *Metrics) relayed(outcome string, in, out int64) { // in: from the provider; out: to it
	if m == nil {
		return
	}
	m.requests.WithLabelValues(outcome).Inc()
	m.bytes.WithLabelValues("in").Add(float64(in))
	m.bytes.WithLabelValues("out").Add(float64(out))
}

func (m *Metrics) discovery() {
	if m != nil {
		m.discover.Inc()
	}
}

func (m *Metrics) forbidden() {
	if m != nil {
		m.refused.Inc()
	}
}

func (m *Metrics) managed(route, outcome string) {
	if m != nil {
		m.manage.WithLabelValues(route, outcome).Inc()
	}
}

func (m *Metrics) minted(kind string) {
	if m != nil {
		m.mints.WithLabelValues(kind).Inc()
	}
}

func (m *Metrics) revokedChild(kind string) {
	if m != nil {
		m.revokes.WithLabelValues(kind).Inc()
	}
}

func (m *Metrics) swept(kind string) {
	if m != nil {
		m.sweeps.WithLabelValues(kind).Inc()
	}
}

// KeyEvent counts a key event (unwrapped, created, rotated).
func (m *Metrics) KeyEvent(event string) { m.keyEvent(event) }

func (m *Metrics) keyEvent(event string) {
	if m != nil {
		m.keyEvents.WithLabelValues(event).Inc()
	}
}
