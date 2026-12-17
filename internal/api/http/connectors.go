package httpapi

import (
	"encoding/json"
	"net"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/ratelimit"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// Connectors (DECISIONS I-1834 to I-1862; docs/interfaces/api.md
// "Connectors"): an account's provider connections, their grants to a
// project's machine, the issuer's public documents, and the connector
// proxy's internal routes.

func (s *Server) connectorsSvc() (*connectors.Service, error) {
	if s.d.Connectors == nil {
		return nil, errf("unavailable", "Connectors are not set up on this server.")
	}
	return s.d.Connectors, nil
}

func (s *Server) listConnectorKinds(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, http.StatusOK, map[string]any{"kinds": connectors.Kinds()})
	return nil
}

func (s *Server) listConnectors(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	vs, err := c.List(r.Context(), userFrom(r.Context()).ID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, vs)
	return nil
}

func (s *Server) createConnector(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	var in connectors.ConnectInput
	if err := decode(r, &in); err != nil {
		return err
	}
	v, err := c.Connect(r.Context(), userFrom(r.Context()).ID, in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, v)
	return nil
}

func (s *Server) getConnector(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	v, err := c.Get(r.Context(), userFrom(r.Context()).ID, r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

func (s *Server) patchConnector(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	var in connectors.PatchInput
	if err := decode(r, &in); err != nil {
		return err
	}
	v, err := c.Patch(r.Context(), userFrom(r.Context()).ID, r.PathValue("name"), in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

func (s *Server) deleteConnector(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	anyway := r.URL.Query().Get("anyway") == "1"
	if err := c.Disconnect(r.Context(), userFrom(r.Context()).ID, r.PathValue("name"), anyway); err != nil {
		return err
	}
	// The last GitHub connector gone leaves App mode, which brings a
	// stored GH_TOKEN back.
	if err := s.pushGitHubToken(r.Context(), userFrom(r.Context()).ID); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) checkConnector(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	v, err := c.Check(r.Context(), userFrom(r.Context()).ID, r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

func (s *Server) putConnectorProjects(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	var body struct {
		Projects []uuid.UUID `json:"projects"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	v, err := c.SetProjects(r.Context(), userFrom(r.Context()).ID, r.PathValue("name"), body.Projects)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

func (s *Server) putConnectorStanding(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	var body struct {
		Standing []connectors.Standing `json:"standing"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	v, err := c.SetStanding(r.Context(), userFrom(r.Context()).ID, r.PathValue("name"), body.Standing)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

func (s *Server) listConnectorGrants(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	gs, err := c.Grants(r.Context(), userFrom(r.Context()).ID, r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, gs)
	return nil
}

func (s *Server) getConnectorSetup(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	st, err := c.SetupFor(r.Context(), userFrom(r.Context()).ID, r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, st)
	return nil
}

func (s *Server) listProjectConnectorGrants(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	p, err := s.userProject(r)
	if err != nil {
		return err
	}
	gs, err := c.ProjectGrants(r.Context(), userFrom(r.Context()).ID, p.ID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, gs)
	return nil
}

func (s *Server) listProjectConnectors(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	p, err := s.userProject(r)
	if err != nil {
		return err
	}
	out, err := c.ProjectConnectors(r.Context(), userFrom(r.Context()).ID, p.ID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// createProjectConnectorGrant is the owner granting unasked.
func (s *Server) createProjectConnectorGrant(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	p, err := s.userProject(r)
	if err != nil {
		return err
	}
	var body struct {
		Connector string `json:"connector"`
		Scope     string `json:"scope"`
		DurationS int    `json:"duration_s"`
		Via       string `json:"via"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	via := "dashboard"
	if body.Via == "cli" {
		via = "cli"
	}
	u := userFrom(r.Context())
	g, err := c.Issue(r.Context(), connectors.IssueInput{UserID: u.ID, Name: body.Connector, ProjectID: p.ID, Scope: body.Scope, DurationS: body.DurationS, Via: via})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, g)
	return nil
}

func (s *Server) deleteProjectConnectorGrant(w http.ResponseWriter, r *http.Request) error {
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	p, err := s.userProject(r)
	if err != nil {
		return err
	}
	gid, err := pathID(r, "grant_id")
	if err != nil {
		return err
	}
	if err := c.Revoke(r.Context(), userFrom(r.Context()).ID, p.ID, gid); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ConnectorProxyHandler is the connector proxy's internal router; the
// listener demands the proxy's client certificate (common name
// connector-proxy).
func (s *Server) ConnectorProxyHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+cpc.APIPathState, s.cproxy(func(w http.ResponseWriter, r *http.Request, c *connectors.Service) error {
		st, err := c.State(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, st)
		return nil
	}))
	mux.HandleFunc("GET "+cpc.APIPathKeys, s.cproxy(func(w http.ResponseWriter, r *http.Request, c *connectors.Service) error {
		ks, err := c.Keys(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, ks)
		return nil
	}))
	mux.HandleFunc("POST "+cpc.APIPathKeys, s.cproxy(func(w http.ResponseWriter, r *http.Request, c *connectors.Service) error {
		var k cpc.KeyRow
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&k); err != nil {
			return errf("invalid", "malformed key row")
		}
		if err := c.PostKey(r.Context(), k); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}))
	mux.HandleFunc("POST "+cpc.APIPathKeysRewrap, s.cproxy(func(w http.ResponseWriter, r *http.Request, c *connectors.Service) error {
		var req cpc.RewrapKeyRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			return errf("invalid", "malformed rewrap request")
		}
		if err := c.RewrapKey(r.Context(), req); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}))
	mux.HandleFunc("POST "+cpc.APIPathEvents, s.cproxy(func(w http.ResponseWriter, r *http.Request, c *connectors.Service) error {
		var ev cpc.EventsRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&ev); err != nil {
			return errf("invalid", "malformed event")
		}
		if err := c.Events(r.Context(), ev); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}))
	return s.wrap(mux, "connector_proxy")
}

func (s *Server) cproxy(h func(w http.ResponseWriter, r *http.Request, c *connectors.Service) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := s.connectorsSvc()
		if err == nil {
			err = h(w, r, c)
		}
		if err != nil {
			s.writeError(w, r, err)
		}
	}
}

// issuer serves https://id.repose.run's discovery document and JWKS
// (DECISIONS I-1854) on the public listener.
func (s *Server) issuerDoc(w http.ResponseWriter, r *http.Request) {
	if s.d.Connectors == nil || s.d.Connectors.Issuer == nil {
		http.NotFound(w, r)
		return
	}
	s.d.Connectors.Issuer.Handler().ServeHTTP(w, r)
}

func (s *Server) allowPublicIP(w http.ResponseWriter, r *http.Request, lim *ratelimit.Limiter) error {
	key := customerIP(r)
	if key == "" {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			key = host
		} else {
			key = r.RemoteAddr
		}
	}
	if ok, retry := lim.Allow(key); !ok {
		secs := max(1, int(retry.Seconds()))
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		return errf("rate_limited", "Too many requests. Try again in a minute.")
	}
	return nil
}

// publicAzureTemplate serves GET /v1/public/azure-template/{token} for Azure
// Portal custom deployments (DECISIONS I-2357). Contains zero secrets.
func (s *Server) publicAzureTemplate(w http.ResponseWriter, r *http.Request) error {
	return s.serveAzureTemplate(w, r, false)
}

// publicAzureTemplateUI serves GET /v1/public/azure-template/{token}/ui
// (createUiDefinition.json) for Azure Portal custom deployments.
func (s *Server) publicAzureTemplateUI(w http.ResponseWriter, r *http.Request) error {
	return s.serveAzureTemplate(w, r, true)
}

func (s *Server) serveAzureTemplate(w http.ResponseWriter, r *http.Request, ui bool) error {
	if err := s.allowPublicIP(w, r, s.azureTemplate); err != nil {
		return err
	}
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	raw, err := c.AzureTemplateByToken(r.Context(), r.PathValue("token"), r.URL.Query().Get("scope"), ui)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
	return nil
}

// publicAzureCallback serves POST /v1/public/azure-setup/{token} for the
// single-use Cloud Shell setup script callback (DECISIONS I-2357).
func (s *Server) publicAzureCallback(w http.ResponseWriter, r *http.Request) error {
	if err := s.allowPublicIP(w, r, s.azureCallback); err != nil {
		return err
	}
	c, err := s.connectorsSvc()
	if err != nil {
		return err
	}
	var in connectors.AzureCallbackInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return errf("invalid", "Malformed Azure setup payload.")
	}
	res, err := c.CompleteAzureSetupCallback(r.Context(), r.PathValue("token"), in)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if res.Status == "propagating" {
		status = http.StatusAccepted
	}
	writeJSON(w, status, res)
	return nil
}
