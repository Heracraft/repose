package connectors

import (
	"context"
	"encoding/json"
	"path"
	"sync"
	"time"

	"github.com/google/uuid"

	cn "github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// AWS grants (DECISIONS I-1914): the api assumes the role with the grant's
// federation token, never handing the machine that token, which could
// assume the whole role. A narrow scope signs as the preset it rides on
// (the trust pins each role to its preset's sub) and adds its session
// policy. The machine gets a config whose credential_process prints the
// credentials file; every 30-minute push renews it.

// awsSeconds is the longest a grant's credentials last; awsLeast is
// STS's shortest session. Within them they end with the grant, so a
// short grant's credentials outlive it by STS's 15 minutes at most.
const (
	awsSeconds = 3600
	awsLeast   = 900
)

// awsReuse is how long before their end cached credentials are taken
// again rather than assumed anew: past the 30-minute push.
const awsReuse = 35 * time.Minute

type awsCached struct {
	scope string
	creds *AWSCreds
}

// awsCache holds each grant's credentials in this process only; a
// restart assumes the role again.
type awsCache struct {
	mu sync.Mutex
	m  map[uuid.UUID]awsCached
}

var awsCreds = &awsCache{m: map[uuid.UUID]awsCached{}}

// awsFiles are a live AWS grant's files, nil when its credentials cannot
// be had (no issuer or STS, STS not answering, a policy past its size):
// the grant stays pending. refused is true when STS refused the role
// (its trust no longer names repose): the connector is then broken, as a
// token a provider refuses is (DECISIONS I-1930).
func (s *Service) awsFiles(ctx context.Context, r *row, g *grant) (files []*hostdv1.ConnectorFile, refused bool) {
	if s.STS == nil || s.Issuer == nil {
		return nil, false
	}
	def := cn.Lookup(cn.KindAWS)
	base, policy := g.Scope, ""
	needs, _, narrow := def.Narrow(g.Scope)
	if narrow {
		base = def.NarrowBase(needs)
	}
	role := r.Inputs[base+"_role_arn"]
	if role == "" {
		return nil, false
	}
	if narrow {
		partition, account, ok := cn.AWSRoleParts(role)
		if !ok {
			return nil, false
		}
		if policy, ok = cn.AWSSessionPolicy(needs, partition, r.Inputs["region"], account); !ok {
			return nil, false
		}
	}
	creds := awsCreds.get(g.ID, g.Scope, s.now())
	if creds == nil {
		tok := s.federationTokenFor(ctx, r, g, base)
		if tok == "" {
			return nil, false
		}
		secs := int(g.ExpiresAt.Sub(s.now()) / time.Second)
		secs = min(max(secs, awsLeast), awsSeconds)
		var err error
		creds, err = s.STS.Credentials(ctx, role, tok, cn.SessionName(g.GuestID.String()), policy, secs)
		if err != nil {
			code := "unreachable"
			if se, ok := err.(*STSError); ok {
				code = se.Code
			}
			s.log().Warn("aws credentials not assumed", "event", "connector_aws_assume", "grant_id", g.ID.String(), "code", code)
			if stsRefused(code) {
				s.setPending(ctx, g, cn.ErrConnectorBroken)
				if err := s.markBroken(ctx, r.ID, "auth_failed"); err != nil {
					s.log().Warn("connector not marked broken", "event", "connector_broken", "connector_id", r.ID.String(), "err", err.Error())
				}
				return nil, true
			}
			return nil, false
		}
		awsCreds.put(g.ID, g.Scope, creds)
	}
	b, _ := json.Marshal(map[string]any{"Version": 1, "AccessKeyId": creds.AccessKeyID, "SecretAccessKey": creds.SecretAccessKey,
		"SessionToken": creds.SessionToken, "Expiration": creds.Expiration.UTC().Format(time.RFC3339)})
	dir := path.Join(cn.GuestDir, r.Name)
	return []*hostdv1.ConnectorFile{
		{Name: cn.AWSConfigFile, Value: cn.AWSConfig(dir, r.Inputs["region"])},
		{Name: cn.AWSCredentialsFile, Value: b},
	}, false
}

// stsRefused is STS refusing the role itself: its trust does not name
// this connector's issuer, audience and sub (AccessDenied), or the
// account has no OIDC provider for repose (InvalidIdentityToken). Both
// are the customer's setup, and no retry fixes them. STS not answering,
// throttling or a session policy it refuses are not.
func stsRefused(code string) bool {
	return code == "AccessDenied" || code == "InvalidIdentityToken"
}

func (c *awsCache) get(id uuid.UUID, scope string, now time.Time) *AWSCreds {
	c.mu.Lock()
	defer c.mu.Unlock()
	if x, ok := c.m[id]; ok && x.scope == scope && x.creds.Expiration.Sub(now) > awsReuse {
		return x.creds
	}
	return nil
}

func (c *awsCache) put(id uuid.UUID, scope string, creds *AWSCreds) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[id] = awsCached{scope: scope, creds: creds}
}

// forget drops ended grants' credentials.
func (c *awsCache) forget(ids ...uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range ids {
		delete(c.m, id)
	}
}
