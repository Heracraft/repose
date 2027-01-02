package httpapi

import (
	"net/http"
)

// registerUserRoutes lists every user route of docs/interfaces/api.md.
func (s *Server) registerUserRoutes() {
	a := func(h handler) handler { return s.authed(h, false) }
	m := s.user
	// Users
	s.route(m, "GET /v1/me", a(s.getMe))
	s.route(m, "PATCH /v1/me", a(s.patchMe))
	s.route(m, "DELETE /v1/me", a(s.deleteMe))
	s.route(m, "POST /v1/me/notify-test", a(s.limited(s.tests, s.notifyTest)))
	s.route(m, "POST /v1/me/slack/install", a(s.slackInstall))
	s.route(m, "GET /v1/me/slack/channels", a(s.slackChannels))
	// Browser notifications (DECISIONS I-1926)
	s.route(m, "POST /v1/me/push-subscriptions", a(s.addPushSubscription))
	s.route(m, "DELETE /v1/me/push-subscriptions/{id}", a(s.deletePushSubscription))
	// The personal layer, machine.nix (DECISIONS I-490)
	s.route(m, "GET /v1/me/config", a(s.getPersonal))
	s.route(m, "PUT /v1/me/config", a(s.limited(s.cfg, s.putPersonal)))
	s.route(m, "GET /v1/me/config/revisions", a(s.listPersonal))
	// Account secrets, for every project of the account (DECISIONS I-697)
	s.route(m, "GET /v1/me/secrets", a(s.listAccountSecrets))
	s.route(m, "PUT /v1/me/secrets/{name}", a(s.putAccountSecret))
	s.route(m, "DELETE /v1/me/secrets/{name}", a(s.deleteAccountSecret))
	// Connectors (DECISIONS I-1834..I-1862): connected once for the
	// account, granted to a project's machine.
	s.route(m, "GET /v1/connectors/kinds", a(s.listConnectorKinds))
	s.route(m, "GET /v1/me/connectors", a(s.listConnectors))
	s.route(m, "POST /v1/me/connectors", a(s.createConnector))
	s.route(m, "GET /v1/me/connectors/{name}", a(s.getConnector))
	s.route(m, "PATCH /v1/me/connectors/{name}", a(s.patchConnector))
	s.route(m, "DELETE /v1/me/connectors/{name}", a(s.deleteConnector))
	s.route(m, "POST /v1/me/connectors/{name}/check", a(s.checkConnector))
	s.route(m, "PUT /v1/me/connectors/{name}/projects", a(s.putConnectorProjects))
	s.route(m, "PUT /v1/me/connectors/{name}/standing", a(s.putConnectorStanding))
	s.route(m, "GET /v1/me/connectors/{name}/grants", a(s.listConnectorGrants))
	s.route(m, "GET /v1/me/connectors/{name}/setup", a(s.getConnectorSetup))
	s.route(m, "GET /v1/connectors/github/install-url", a(s.getGitHubInstallURL))
	s.route(m, "POST /v1/connectors/github/setup", a(s.postGitHubSetup))
	s.route(m, "GET /v1/connectors/github/repos", a(s.getGitHubRepos))
	s.route(m, "GET /v1/projects/{id}/connectors", a(s.listProjectConnectors))
	s.route(m, "GET /v1/projects/{id}/connector-grants", a(s.listProjectConnectorGrants))
	s.route(m, "POST /v1/projects/{id}/connector-grants", a(s.createProjectConnectorGrant))
	s.route(m, "DELETE /v1/projects/{id}/connector-grants/{grant_id}", a(s.deleteProjectConnectorGrant))
	// The OIDC issuer's public documents, served at the issuer's root
	// (https://id.repose.run, DECISIONS I-1854).
	m.HandleFunc("GET /.well-known/openid-configuration", s.issuerDoc)
	m.HandleFunc("GET /jwks.json", s.issuerDoc)
	// Public Azure UAMI onboarding routes (DECISIONS I-2357): short-lived
	// connector-scoped tokens serving compiled ARM templates to portal.azure.com
	// and accepting single-use Cloud Shell setup callbacks.
	s.route(m, "GET /v1/public/azure-template/{token}", s.publicAzureTemplate)
	s.route(m, "GET /v1/public/azure-template/{token}/ui", s.publicAzureTemplateUI)
	s.route(m, "POST /v1/public/azure-setup/{token}", s.publicAzureCallback)
	// API tokens (DECISIONS I-1314): a login's routes, never a token's.
	s.route(m, "GET /v1/me/tokens", a(s.listTokens))
	s.route(m, "POST /v1/me/tokens", a(s.createToken))
	s.route(m, "DELETE /v1/me/tokens/{name}", a(s.deleteToken))
	// The hosts a user owns (DECISIONS I-1366). The hosts repose runs
	// are the operator's and are on none of these.
	s.route(m, "GET /v1/hosts", a(s.listHosts))
	s.route(m, "POST /v1/hosts", a(s.createHost))
	s.route(m, "GET /v1/hosts/storage", a(s.getHostStorage))
	s.route(m, "PUT /v1/hosts/storage", a(s.putHostStorage))
	s.route(m, "POST /v1/hosts/storage/test", a(s.testHostStorage))
	s.route(m, "DELETE /v1/hosts/storage", a(s.deleteHostStorage))
	s.route(m, "DELETE /v1/hosts/{id}", a(s.deleteHost))
	s.route(m, "POST /v1/hosts/{id}/restart", a(s.restartHost))
	s.route(m, "GET /v1/hosts/{id}/ops/{op_id}", a(s.getHostOp))
	// The owner's update hold (DECISIONS I-2066).
	s.route(m, "PUT /v1/hosts/{id}/freeze", a(s.setHostFreeze))
	s.route(m, "PUT /v1/hosts/{id}/voice", a(s.setHostVoice))
	s.route(m, "PUT /v1/hosts/{id}/update-hold", a(s.setUpdateHold))
	s.route(m, "DELETE /v1/hosts/{id}/update-hold", a(s.clearUpdateHold))
	// Account-wide host GPU voice dictation (DECISIONS I-2819).
	s.route(m, "GET /v1/voice/status", a(s.voiceStatus))
	s.route(m, "POST /v1/voice/warm", a(s.voiceWarm))
	s.route(m, "POST /v1/voice/transcribe", a(s.voiceTranscribe))
	// Projects
	s.route(m, "GET /v1/projects", a(s.listProjects))
	s.route(m, "POST /v1/projects", a(s.createProject))
	s.route(m, "GET /v1/projects/destroyed", a(s.listDestroyed))
	s.route(m, "POST /v1/projects/restore", a(s.restoreByName))
	s.route(m, "GET /v1/projects/{id}", a(s.getProject))
	s.route(m, "PATCH /v1/projects/{id}", a(s.patchProject))
	s.route(m, "DELETE /v1/projects/{id}", a(s.destroyProject))
	s.route(m, "POST /v1/projects/{id}/start", a(s.startProject))
	s.route(m, "POST /v1/projects/{id}/stop", a(s.stopProject))
	s.route(m, "POST /v1/projects/{id}/wake", a(s.wakeProject))
	s.route(m, "POST /v1/projects/{id}/freeze", a(s.freezeProject))
	s.route(m, "POST /v1/projects/{id}/agents", a(s.startAgent))
	s.route(m, "GET /v1/projects/{id}/ops/{op_id}", a(s.getOp))
	s.route(m, "GET /v1/projects/{id}/ops/{op_id}/log", s.authed(s.opLog, true))
	s.route(m, "POST /v1/projects/{id}/resize", a(s.resizeProject))
	s.route(m, "GET /v1/projects/{id}/route", a(s.projectRoute))
	s.route(m, "GET /v1/projects/{id}/relay", a(s.getRelay))
	s.route(m, "PUT /v1/projects/{id}/relay", a(s.putRelay))
	s.route(m, "GET /v1/projects/{id}/samples", a(s.projectSamples))
	// Config
	s.route(m, "GET /v1/projects/{id}/config", a(s.getConfig))
	s.route(m, "PUT /v1/projects/{id}/config", a(s.limited(s.cfg, s.putConfig)))
	s.route(m, "GET /v1/projects/{id}/config/revisions", a(s.listRevisions))
	s.route(m, "POST /v1/projects/{id}/config/revisions/{rev}/apply", a(s.applyRevision))
	s.route(m, "GET /v1/catalog", a(s.catalog))
	// Certificates
	s.route(m, "POST /v1/certs", a(s.limited(s.certs, s.issueCert)))
	s.route(m, "POST /v1/certs/revoke", a(s.revokeCert))
	// Secrets
	s.route(m, "GET /v1/projects/{id}/secrets", a(s.listSecrets))
	s.route(m, "PUT /v1/projects/{id}/secrets/{name}", a(s.putSecret))
	s.route(m, "DELETE /v1/projects/{id}/secrets/{name}", a(s.deleteSecret))
	// Webhook routes: a public URL into the project's machine
	// (DECISIONS I-1110)
	s.route(m, "GET /v1/projects/{id}/webhooks", a(s.listWebhooks))
	s.route(m, "POST /v1/projects/{id}/webhooks", a(s.putWebhook))
	s.route(m, "GET /v1/projects/{id}/webhooks/{name}", a(s.getWebhook))
	s.route(m, "DELETE /v1/projects/{id}/webhooks/{name}", a(s.deleteWebhook))
	s.route(m, "POST /v1/projects/{id}/webhooks/{name}/rotate", a(s.rotateWebhook))
	// Triggers (DECISIONS I-1248..I-1262).
	s.route(m, "GET /v1/projects/{id}/triggers", a(s.listTriggers))
	s.route(m, "POST /v1/projects/{id}/triggers", a(s.putTrigger))
	s.route(m, "GET /v1/projects/{id}/triggers/{name}", a(s.getTrigger))
	s.route(m, "DELETE /v1/projects/{id}/triggers/{name}", a(s.deleteTrigger))
	s.route(m, "POST /v1/projects/{id}/triggers/{name}/fire", a(s.fireTrigger))
	// Every project's runs in one listing, which is what "what did my
	// agents do last night" asks (I-1256), beside the per-project one.
	s.route(m, "GET /v1/trigger-runs", a(s.listAllTriggerRuns))
	s.route(m, "GET /v1/projects/{id}/trigger-runs", a(s.listTriggerRuns))
	s.route(m, "GET /v1/projects/{id}/trigger-runs/{run_id}", a(s.getTriggerRun))
	// The dashboard's view of the machine browser (DECISIONS I-1216).
	// The stream route carries no project id on purpose: the ticket names
	// the project, and the handler resolves nothing a caller chose.
	s.route(m, "POST /v1/projects/{id}/browser/view", a(s.limitedMint(s.mintBrowserView)))
	s.route(m, "GET /v1/browser/stream", s.browserStream)
	// Hosted Workspace proxy, stream tickets and Option A1 app previews
	// (DECISIONS I-2083, I-2087). The two stream routes carry no project id:
	// the cookie ticket names the project. Account-wide Workspace UI state
	// syncs across browsers, mobile and desktop (DECISIONS I-2349).
	s.route(m, "GET /v1/me/workspace-state", a(s.getWorkspaceState))
	s.route(m, "PUT /v1/me/workspace-state", a(s.putWorkspaceState))
	// The thread index a new device reads to list a resting machine's
	// threads (DECISIONS I-2609).
	s.route(m, "GET /v1/me/workspace-threads", a(s.listWorkspaceThreads))
	s.route(m, "PUT /v1/projects/{id}/workspace-threads", a(s.putWorkspaceThreads))
	s.route(m, "POST /v1/projects/{id}/workspace/stream-ticket", a(s.mintWorkspaceStreamTicket))
	s.route(m, "GET /v1/projects/{id}/workspace/{path...}", a(s.proxyWorkspace))
	s.route(m, "POST /v1/projects/{id}/workspace/{path...}", a(s.proxyWorkspace))
	s.route(m, "PUT /v1/projects/{id}/workspace/{path...}", a(s.proxyWorkspace))
	s.route(m, "PATCH /v1/projects/{id}/workspace/{path...}", a(s.proxyWorkspace))
	s.route(m, "DELETE /v1/projects/{id}/workspace/{path...}", a(s.proxyWorkspace))
	s.route(m, "GET /v1/workspace/stream/events", s.workspaceStreamEvents)
	s.route(m, "GET /v1/workspace/stream/pty", s.workspaceStreamPTY)
	s.route(m, "POST /v1/projects/{id}/preview/mint", a(s.mintPreview))
	// Snapshots
	s.route(m, "GET /v1/snapshots", a(s.listAllSnapshots))
	s.route(m, "GET /v1/projects/{id}/snapshots", a(s.listSnapshots))
	s.route(m, "POST /v1/projects/{id}/snapshots", a(s.createSnapshot))
	s.route(m, "POST /v1/projects/{id}/snapshots/{sid}/restore", a(s.restoreSnapshot))
	s.route(m, "POST /v1/projects/{id}/fork", a(s.forkRemoved))
	// Events and logs
	s.route(m, "GET /v1/projects/{id}/events", a(s.listEvents))
	s.route(m, "GET /v1/projects/{id}/logs", a(s.projectLogs))
	// A message for the project's agent, `repose say` (DECISIONS I-1144)
	s.route(m, "POST /v1/projects/{id}/say", a(s.sayToAgent))
	s.route(m, "GET /v1/projects/{id}/says", a(s.listSays))
	// Questions from repose-ask (DECISIONS I-245)
	s.route(m, "GET /v1/questions", a(s.listQuestions))
	s.route(m, "GET /v1/projects/{id}/questions", a(s.listProjectQuestions))
	s.route(m, "POST /v1/projects/{id}/questions/{qid}/answer", a(s.answerQuestion))
	s.route(m, "POST /v1/projects/{id}/questions/{qid}/cancel", a(s.cancelQuestion))
	s.route(m, "POST /v1/projects/{id}/questions/{qid}/hold", a(s.holdQuestion))
	// Usage and billing (DECISIONS I-289). POST /v1/billing/waitlist and
	// GET /v1/public/seats are the seats workstream's (I-290).
	s.route(m, "GET /v1/usage", a(s.usage))
	s.route(m, "GET /v1/billing", a(s.billingOverview))
	s.route(m, "POST /v1/billing/checkout", a(s.billingCheckout))
	s.route(m, "POST /v1/billing/plan", a(s.billingPlan))
	s.route(m, "POST /v1/billing/cancel", a(s.billingCancel))
	s.route(m, "POST /v1/billing/resume", a(s.billingResume))
	s.route(m, "POST /v1/billing/portal", a(s.billingPortal))
	s.route(m, "GET /v1/billing/invoices", a(s.billingInvoices))
	// Hosted trial passes (DECISIONS I-2111, I-2112) and cardless Cloud Solo
	// trials (DECISIONS I-2361, I-2362).
	s.route(m, "GET /v1/public/passes/{code}", s.publicPass)
	s.route(m, "POST /v1/billing/passes/redeem", a(s.limited(s.passRedeem, s.billingRedeemPass)))
	s.route(m, "POST /v1/billing/cloud-trial", a(s.limited(s.passRedeem, s.billingActivateCloudTrial)))
	// The seats waitlist (DECISIONS I-290); /public/seats is the landing
	// page's count and needs no token.
	s.route(m, "POST /v1/billing/waitlist", a(s.billingWaitlist))
	s.route(m, "GET /v1/public/seats", s.publicSeats)
	// The signed hostd rollout channel every owned host reads, no token
	// (DECISIONS I-2064).
	s.route(m, "GET /v1/public/hostd-channel", s.publicHostdChannel)
	// The base image a new host starts with before it has joined, no token
	// (DECISIONS I-2676).
	s.route(m, "GET /v1/public/base", s.publicBase)
	// Polar authenticates itself with the Standard Webhooks headers, so the
	// webhook carries no bearer token; cap per client IP to shed floods.
	s.route(m, "POST /v1/billing/webhook", s.limitedWebhookIP(BillingWebhookRate, s.billingWebhook))
}

// registerInternalRoutes lists the gateway routes; the listener's mTLS
// is the authentication.
func (s *Server) registerInternalRoutes() {
	m := s.internal
	s.route(m, "GET /v1/internal/route", s.internalRoute)
	s.route(m, "POST /v1/internal/wake", s.internalWake)
	s.route(m, "GET /v1/internal/revoked", s.internalRevoked)
	s.route(m, "GET /v1/internal/ca", s.internalCA)
	s.route(m, "POST /v1/internal/sessions", s.internalSessions)
	s.route(m, "GET /v1/internal/hosts", s.internalHosts)
	s.route(m, "POST /v1/internal/gateway-certs", s.internalGatewayCerts)
	s.route(m, "POST /v1/internal/events", s.internalEvents)
	// The edge's webhook side (DECISIONS I-1110): the route table it
	// holds in memory, the state a delivery reads by project id, the
	// start a --start route asks for, and the delivery batches.
	s.route(m, "GET /v1/internal/webhook-routes", s.internalWebhookRoutes)
	s.route(m, "POST /v1/internal/webhook-start", s.internalWebhookStart)
	s.route(m, "POST /v1/internal/webhook-deliveries", s.internalWebhookDeliveries)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { s.healthz(w, r) })
}
