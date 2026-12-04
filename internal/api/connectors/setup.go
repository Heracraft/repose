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
	Issuer     string       `json:"issuer"`
	Audience   string       `json:"audience"`
	Scopes     []SetupScope `json:"scopes"`
	Template   string       `json:"template,omitempty"`
	ConsoleURL string       `json:"console_url,omitempty"`
	// Commands is a shell script that makes the setup with the
	// provider's CLI (az, gcloud; slice D), titled CommandsTitle.
	Commands      string `json:"commands,omitempty"`
	CommandsTitle string `json:"commands_title,omitempty"`
}

// SetupScope is one scope's subject, the role AWS's template names, and
// slice D's per-scope facts: for Azure the identity whose federated
// credential names Sub and that credential as az takes it, for GCP the
// principal the scope's roles are granted to.
type SetupScope struct {
	cn.AWSScope
	ClientID   string `json:"client_id,omitempty"`
	Credential string `json:"credential,omitempty"`
	Principal  string `json:"principal,omitempty"`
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
		var scopes []cn.AWSScope
		scopes, out.Template = cn.AWSSetup(iss, out.Audience, r.ID.String(), r.Name)
		for _, sc := range scopes {
			out.Scopes = append(out.Scopes, SetupScope{AWSScope: sc})
		}
		region := r.Inputs["region"]
		if region == "" {
			region = "us-east-1"
		}
		out.ConsoleURL = cn.AWSConsoleURL(region)
		return out, nil
	}
	for _, sc := range def.Scopes {
		out.Scopes = append(out.Scopes, SetupScope{AWSScope: cn.AWSScope{Name: sc.Name, Sub: cn.FederationSub(r.ID.String(), sc.Name)}})
	}
	switch r.Kind {
	case cn.KindAzure:
		azureSetup(r, out)
	case cn.KindGCP:
		gcpSetup(r, out)
	}
	return out, nil
}
