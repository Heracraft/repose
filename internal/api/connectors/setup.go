package connectors

import (
	"context"

	"github.com/google/uuid"

	cn "github.com/heracraft/repose/internal/connectors"
)

// Setup is what the owner does at the provider for a federated connector
// (GET /v1/me/connectors/{name}/setup): the issuer, the audience, each
// scope's `sub`, and for AWS a CloudFormation template that makes the
// identity provider and one role per scope, each trusting only its own
// scope's sub (DECISIONS I-1854).
type Setup struct {
	Issuer     string        `json:"issuer"`
	Audience   string        `json:"audience"`
	Scopes     []cn.AWSScope `json:"scopes"`
	Template   string        `json:"template,omitempty"`
	ConsoleURL string        `json:"console_url,omitempty"`
}

// SetupFor returns the setup of the account's connector name.
func (s *Service) SetupFor(ctx context.Context, userID uuid.UUID, name string) (*Setup, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	r, err := s.byName(ctx, s.Pool, userID, name)
	if err != nil {
		return nil, err
	}
	def := cn.Lookup(r.Kind)
	if def == nil || def.Method != cn.MethodFederate {
		return nil, refuse(400, "invalid", "Only a federated connector has a setup to make at the provider.")
	}
	iss := "https://id.repose.run"
	if s.Issuer != nil {
		iss = s.Issuer.URL
	}
	out := &Setup{Issuer: iss, Audience: r.Inputs["audience"]}
	if r.Kind == cn.KindAWS {
		out.Scopes, out.Template = cn.AWSSetup(iss, out.Audience, r.ID.String(), r.Name)
		region := r.Inputs["region"]
		if region == "" {
			region = "us-east-1"
		}
		out.ConsoleURL = cn.AWSConsoleURL(region)
		return out, nil
	}
	for _, sc := range def.Scopes {
		out.Scopes = append(out.Scopes, cn.AWSScope{Name: sc.Name, Sub: cn.FederationSub(r.ID.String(), sc.Name)})
	}
	return out, nil
}
