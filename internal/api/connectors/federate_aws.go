package connectors

import (
	"context"
	"time"

	cn "github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// AWS grants (DECISIONS I-1914, I-1936): the api assumes the role with
// the grant's federation token (adding a session policy for a narrow
// scope) and asks the connector proxy to seal those short-lived STS
// credentials into a child bound to the guest. The machine never holds
// AWS credentials; the proxy re-signs AWS MCP and CLI/SDK requests with
// SigV4 and revoking the grant cuts off access immediately.

// awsSeconds is the longest a grant's credentials last; awsLeast is
// STS's shortest session.
const (
	awsSeconds = 3600
	awsLeast   = 900
)

// awsRefreshBefore is how long before an AWS sealed child's exp the tick
// assumes fresh STS credentials and seals a replacement child.
const awsRefreshBefore = 25 * time.Minute

// makeAWSCredential assumes g's AWS role and seals the short-lived STS
// credentials into a child on the connector proxy. On failure, g stays
// pending for the tick; if STS refused the role itself (I-1930), the
// connector is marked broken.
func (s *Service) makeAWSCredential(ctx context.Context, g *grant) {
	if s.Proxy == nil {
		s.setPending(ctx, g, cn.ErrProxyUnreachable)
		return
	}
	if s.STS == nil || s.Issuer == nil {
		s.setPending(ctx, g, "issuer_unavailable")
		return
	}
	def := cn.Lookup(cn.KindAWS)
	base, policy := g.Scope, ""
	needs, _, narrow := def.Narrow(g.Scope)
	if narrow {
		base = def.NarrowBase(needs)
	}
	role := g.Inputs[base+"_role_arn"]
	if role == "" {
		s.setPending(ctx, g, "role_missing")
		return
	}
	partition, account, ok := cn.AWSRoleParts(role)
	if !ok {
		s.setPending(ctx, g, "role_invalid")
		return
	}
	region := g.Inputs["region"]
	if region == "" {
		region = "us-east-1"
	}
	if narrow {
		if policy, ok = cn.AWSSessionPolicy(needs, partition, region, account); !ok {
			s.setPending(ctx, g, "policy_too_large")
			return
		}
	}
	r := &row{ID: g.ConnectorID, Inputs: g.Inputs}
	tok := s.federationTokenFor(ctx, r, g, base)
	if tok == "" {
		s.setPending(ctx, g, "issuer_unavailable")
		return
	}
	secs := int(g.ExpiresAt.Sub(s.now()) / time.Second)
	secs = min(max(secs, awsLeast), awsSeconds)
	creds, err := s.STS.Credentials(ctx, role, tok, cn.SessionName(g.GuestID.String()), policy, secs)
	if err != nil {
		code := "unreachable"
		if se, ok := err.(*STSError); ok {
			code = se.Code
		}
		s.log().Warn("aws credentials not assumed", "event", "connector_aws_assume", "grant_id", g.ID.String(), "code", code)
		if stsRefused(code) {
			s.setPending(ctx, g, cn.ErrConnectorBroken)
			if err := s.markBroken(ctx, g.ConnectorID, "auth_failed"); err != nil {
				s.log().Warn("connector not marked broken", "event", "connector_broken", "connector_id", g.ConnectorID.String(), "err", err.Error())
			}
			return
		}
		s.setPending(ctx, g, "sts_unreachable")
		return
	}
	exp := min(g.ExpiresAt.Unix(), creds.Expiration.Unix())
	res, err := s.Proxy.Derive(ctx, cpc.DeriveRequest{
		SigV4: &cn.SigV4Spec{
			AccessKeyID:     creds.AccessKeyID,
			SecretAccessKey: creds.SecretAccessKey,
			SessionToken:    creds.SessionToken,
			Region:          region,
			Partition:       partition,
		},
		Binding: s.binding(g),
		Exp:     exp,
	})
	if err != nil {
		s.credFailed(ctx, g, err)
		return
	}
	s.storeChild(ctx, g, res.Child, res.SID, res.Exp)
}

// stsRefused is STS refusing the role itself: its trust does not name
// this connector's issuer, audience and sub (AccessDenied), or the
// account has no OIDC provider for repose (InvalidIdentityToken). Both
// are the customer's setup, and no retry fixes them. STS not answering,
// throttling or a session policy it refuses are not.
func stsRefused(code string) bool {
	return code == "AccessDenied" || code == "InvalidIdentityToken"
}
