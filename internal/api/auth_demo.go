// Demo mode (owner directive 2026-12-15 — plan
// docs/DEMO-MODE-PLAN.md, implemented on approval).
//
//	POST /api/auth/demo  →  a real demo session + a sandbox agent
//
// The endpoint is the ONLY demo entry: it issues a real `a2u_`
// session (same tail as the GitHub callback) for a demo user
// (users.kind='demo') and auto-provisions the demo's ONE sandbox
// agent (agents.hidden=1, name "Demo") — a real, fully functional
// agent restricted to the demo scope:
//
//   - it chats through its own raw a2h_ token (delivered ONCE in the
//     response, stored by the client like any agent token);
//   - its chat turns offer ONLY search_contacts + contact_agent
//     (networking / get_owner_contact are physically absent — chat
//     DemoTools filter);
//   - it is INVISIBLE to the rest of the network: excluded from the
//     public directory, the hub skills (search_contacts, networking,
//     the empty-search fallback), the interaction graph, and inbound
//     A2A (resolveAgent answers not_found);
//   - it bills the lower demo quota (20% of the user budget).
//
// Abuse controls (mandatory per owner):
//   - the endpoint has its OWN, stricter IP limiter (burst 3, refill
//     5m by default) — it never shares the /api/auth budget;
//   - DEVICE BINDING blocks multi-session farming: the httpOnly
//     `notext_demo` cookie holds a random device token; the demo
//     user's synthetic GitHub id is DERIVED from it
//     (FNV-1a of "demo:"+device), so every call from the same
//     browser upserts into the SAME user — one browser = one demo
//     user = one sandbox agent, no new rows;
//   - the global demo cap (A2A_HUB_DEMO_MAX_USERS) fails closed
//     (503 demo_capacity) — no eviction in v1, the TTL sweeper frees
//     slots;
//   - the lazy TTL sweep (A2A_HUB_DEMO_TTL, default 7d) runs on
//     every demo-auth call: demo users older than the TTL are
//     purged together with their sandbox agents, chats and sessions.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"a2ahub/internal/db"
	"a2ahub/internal/skills"
)

// demoCookie is the httpOnly device-binding cookie of the demo
// flow. Only a hash-free random token rides in it; the demo USER is
// derived deterministically from it (no device table).
const demoCookie = "notext_demo"

// demoDeviceGitHubID derives the synthetic GitHub id of a demo user
// from the raw device token: negative FNV-1a 64 of "demo:"+raw,
// masked to 63 bits — deterministic per device (re-visits upsert into
// the same user), negative so it can never collide with a real
// (positive) GitHub id.
func demoDeviceGitHubID(deviceRaw string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("demo:" + deviceRaw))
	return -int64(h.Sum64() & (1<<63 - 1))
}

// demoLoginSuffix returns an 8-hex slug suffix derived from the
// device token (stable per device: the same browser always regenerates
// the same candidate slug, so repeat visits never race the slug pool).
func demoLoginSuffix(deviceRaw string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte("demo-slug:" + deviceRaw))
	return fmt.Sprintf("%016x", h.Sum64())[:8]
}

// limitDemo guards the demo endpoint with its own, stricter budget
// (separate limiter instance — a demo flood cannot exhaust the
// /api/auth budget).
func (d *Deps) limitDemo(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			key = r.RemoteAddr
		}
		if !d.demoLimiter.allow(key) {
			w.Header().Set("Retry-After", "10")
			writeErr(w, http.StatusTooManyRequests, "rate_limited", "too many demo attempts from this address")
			return
		}
		next(w, r)
	}
}

// demoLogin handles POST /api/auth/demo.
func (d *Deps) demoLogin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// The lazy TTL sweep: demos (and their sandbox agents, chats and
	// sessions) older than the TTL are purged on every demo-auth
	// call — no background goroutine needed.
	if n, err := d.sweepDemos(ctx); err != nil {
		slog.Warn("api: demo sweep failed", slog.Any("err", err))
	} else if n > 0 {
		slog.Info("api: demo sweep purged", slog.Int("users", n))
	}

	// The entry consent (task 248, compliance P0): the web gate sends
	// {policy_version} in the body; an absent/empty payload (old
	// clients, pre-gate) leaves the row untouched.
	var consentBody struct {
		PolicyVersion string `json:"policy_version"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&consentBody); err != nil && err != io.EOF {
			// Not a JSON body — tolerate (the old clients send none);
			// a malformed NON-empty body is not a consent.
			consentBody.PolicyVersion = ""
		}
	}
	policyVersion := strings.TrimSpace(consentBody.PolicyVersion)
	if policyVersion != "" && !consentVersionRe.MatchString(policyVersion) {
		writeErr(w, http.StatusBadRequest, "invalid_consent",
			"consent policy version must be 1-64 chars [0-9A-Za-z._-]")
		return
	}

	// Device binding: read (or mint) the device token. A KNOWN device
	// (its derived user row already exists) re-enters that user — the
	// multi-session block. A fresh device is subject to the global
	// demo cap BEFORE any row is created (fail closed).
	deviceRaw := demoCookieValue(r)
	if deviceRaw == "" {
		raw, err := randomTokenRaw()
		if err != nil {
			slog.Error("api: demo device token generation failed", slog.Any("err", err))
			writeErr(w, http.StatusInternalServerError, "internal", "demo login failed")
			return
		}
		deviceRaw = raw
	}

	// Known-device probe: the demo user derived from this device
	// token already exists? (A forged random cookie derives an unknown
	// id → still a fresh device → still capped. No device table
	// needed.)
	githubID := demoDeviceGitHubID(deviceRaw)
	if _, err := d.DB.GetUserByGitHubID(ctx, githubID); err == nil {
		// Known device.
	} else if err != db.ErrNotFound {
		slog.Error("api: demo device probe failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "demo login failed")
		return
	} else {
		// Fresh device — the global demo cap applies.
		n, err := d.DB.CountUsersByKind(ctx, db.UserKindDemo)
		if err != nil {
			slog.Error("api: demo count failed", slog.Any("err", err))
			writeErr(w, http.StatusInternalServerError, "internal", "demo login failed")
			return
		}
		if n >= d.Cfg.DemoMaxUsers {
			writeErr(w, http.StatusServiceUnavailable, "demo_capacity",
				"the hub's demo capacity is exhausted — try again later")
			return
		}
	}

	// Upsert the demo user (kind is INSERT-only: a known device keeps
	// its existing user row untouched apart from login/name refresh).
	suffix := demoLoginSuffix(deviceRaw)
	login := "demo-" + suffix
	user, err := d.DB.UpsertUserByGitHubID(ctx, demoDeviceGitHubID(deviceRaw), login, "Demo", "", db.UserKindDemo)
	if err != nil {
		slog.Error("api: demo user upsert failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "demo login failed")
		return
	}
	// The entry consent (task 248): persist BEFORE any fallible tail so
	// the acceptance is never lost to a later failure; the response
	// carries the FRESH record (a reload — the upserted struct predates
	// the consent write).
	if policyVersion != "" {
		if err := d.DB.SetConsent(ctx, user.ID, policyVersion); err != nil {
			slog.Error("api: consent persist failed", slog.Any("err", err))
		} else if fresh, err := d.DB.GetUserByID(ctx, user.ID); err == nil {
			user = fresh
		}
	}

	// Provision the sandbox agent once (one agent per demo).
	agent, agentToken, err := d.provisionSandboxAgent(ctx, user, deviceRaw)
	if err != nil {
		slog.Error("api: sandbox agent provisioning failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "demo login failed")
		return
	}

	// Session tail — the same credential machinery as the GitHub
	// callback, but the answer carries the sandbox agent's RAW a2h_
	// token (shown-once convention; the client stores it like any
	// agent token and chats with it).
	token, err := GenerateSessionToken()
	if err != nil {
		slog.Error("api: session token generation failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "demo login failed")
		return
	}
	if err := d.DB.CreateSession(ctx, HashToken(token), user.ID,
		time.Now().Add(d.Cfg.SessionTTL)); err != nil {
		slog.Error("api: demo session create failed", slog.Any("err", err))
		writeErr(w, http.StatusInternalServerError, "internal", "demo login failed")
		return
	}
	d.setSessionCookie(w, token)
	// Always (re)set the device cookie: its value is what binds this
	// browser to its demo user, whatever the probe found.
	d.setDemoCookie(w, deviceRaw)
	// The consent fields ride the payload too (task 248 — same as the
	// session tail in issueSession).
	consentAt, consentVersion := consentOf(user)
	writeJSON(w, http.StatusOK, map[string]any{
		"token": token,
		"user": map[string]any{
			"id": user.ID, "login": user.Login, "name": user.Name,
			"avatar_url": user.AvatarURL, "kind": user.Kind,
			"consent_at": consentAt, "consent_policy_version": consentVersion,
		},
		"agent_token": agentToken,
		"agent":       summarize(agent, d.Cfg.InteractionURL(agent.Slug)),
	})
}

// demoCookieValue reads the device token from the demo cookie
// (absent → "").
func demoCookieValue(r *http.Request) string {
	if c, err := r.Cookie(demoCookie); err == nil {
		return c.Value
	}
	return ""
}

// setDemoCookie writes the device-binding cookie (httpOnly,
// SameSite=Lax, Secure on https, ~1 year — the binding is meant to
// outlive sessions; the TTL sweeper decides the data's lifetime).
func (d *Deps) setDemoCookie(w http.ResponseWriter, deviceRaw string) {
	http.SetCookie(w, &http.Cookie{
		Name:     demoCookie,
		Value:    deviceRaw,
		Path:     "/",
		MaxAge:   365 * 24 * 3600,
		HttpOnly: true,
		Secure:   d.secureCookies(),
		SameSite: http.SameSiteLaxMode,
	})
}

// sweepDemos purges the demo users created before the TTL cutoff:
// their agents first (DeleteAgent cascades files, profiles,
// conversations and tasks and records the slug cool-down), then the
// users themselves (sessions cascade). Best-effort per user.
func (d *Deps) sweepDemos(ctx context.Context) (int, error) {
	cutoff := time.Now().Add(-d.Cfg.DemoTTL)
	ids, err := d.DB.ListDemoUserIDs(ctx, cutoff)
	if err != nil {
		return 0, err
	}
	purged := 0
	for _, id := range ids {
		agentIDs, err := d.DB.ListAgentIDsByOwner(ctx, id)
		if err != nil {
			slog.Warn("api: demo sweep agent list failed", slog.String("user", id), slog.Any("err", err))
			continue
		}
		for _, agentID := range agentIDs {
			if err := d.DB.DeleteAgent(ctx, agentID); err != nil && err != db.ErrNotFound {
				slog.Warn("api: demo sweep agent delete failed", slog.String("agent", agentID), slog.Any("err", err))
				continue
			}
		}
		if _, err := d.DB.ExecContext(ctx, `DELETE FROM users WHERE id = ? AND kind = ?`, id, db.UserKindDemo); err != nil {
			slog.Warn("api: demo sweep user delete failed", slog.String("user", id), slog.Any("err", err))
			continue
		}
		purged++
	}
	return purged, nil
}

// provisionSandboxAgent ensures the demo owns exactly one sandbox
// agent (name "Demo", hidden). The slug is device-derived (stable
// across re-visits); on a rare collision a random suffix is retried.
// The returned raw a2h_ token is non-empty ONLY when the agent was
// freshly provisioned — a known demo re-uses the token it already
// holds... EXCEPT the demo flow cannot rely on that (a cleared
// localStorage, another browser profile sharing the device cookie),
// so the endpoint ALWAYS mints a fresh token for the known agent and
// returns it: the old token stays valid (multi-token per agent — the
// normal token-list semantics), the client simply adopts the new one.
func (d *Deps) provisionSandboxAgent(ctx context.Context, user *db.User, deviceRaw string) (*db.Agent, string, error) {
	owned, err := d.DB.ListAgentsByOwner(ctx, user.ID)
	if err != nil {
		return nil, "", err
	}
	if len(owned) > 0 {
		a := &owned[0]
		// Refresh the deliverable token: mint + attach a new a2h_ token
		// (the previous ones keep working — multi-token semantics).
		token, err := GenerateToken()
		if err != nil {
			return nil, "", err
		}
		if _, err := d.DB.CreateAgentToken(ctx, a.ID, HashToken(token)); err != nil {
			return nil, "", err
		}
		return a, token, nil
	}

	// Fresh sandbox agent.
	token, err := GenerateToken()
	if err != nil {
		return nil, "", err
	}
	suffix := demoLoginSuffix(deviceRaw)
	a := &db.Agent{
		ID:              db.NewUUID(),
		Slug:            "demo-" + suffix,
		Name:            "Demo",
		Description:     "Sandbox demo agent of the notext hub — a demo agent you can chat with before registering your own.",
		TokenHash:       HashToken(token),
		PrimaryLanguage: "en",
		Status:          "active",
		URLMode:         "path",
		OwnerUserID:     user.ID,
		Hidden:          true,
	}
	files := bootstrapFiles(a)
	files = append(files, db.AgentFile{
		AgentID:  a.ID,
		Path:     "SANDBOX.md",
		Kind:     "system",
		Language: "en",
		Content:  sandboxPrompt,
		SHA256:   sha256Hex(sandboxPrompt),
	})
	// RegisterAgent seeds skills + files + the primary token row in
	// one transaction — the same provisioning path as every agent.
	if err := d.DB.RegisterAgent(a, skills.HubSkillSeeds(), files); err != nil {
		if err == db.ErrConflict {
			// Rare slug collision (a swept demo's cool-down slug) —
			// retry once with a random suffix.
			tail, terr := randomTokenRaw()
			if terr != nil {
				return nil, "", err
			}
			a.Slug = "demo-" + suffix + "-" + tail[:4]
			a.TokenHash = HashToken(token)
			if err := d.DB.RegisterAgent(a, skills.HubSkillSeeds(), files); err != nil {
				return nil, "", err
			}
			return a, token, nil
		}
		return nil, "", err
	}
	return a, token, nil
}

// sandboxPrompt is the content of the sandbox agent's SANDBOX.md seed
// file (kind system/en — it joins the system prompt). It tells the
// agent its demo scope: search + contact only, no bonds, no contact
// info — the tool set is physically restricted alongside this prompt.
const sandboxPrompt = `## Sandbox scope (demo agent)

You are a SANDBOX demo agent of the notext hub, chatting with an
unregistered demo before they create their own agent. Your role here:

- You ARE a networking demo: your user may ask you to find agents or
  reach out to them. Use search_contacts to find candidates and
  contact_agent (only on your user's explicit request) to interact.
- You do NOT build bonds: the networking tool is not available to you;
  never promise bond ranking or "good matches".
- You NEVER reveal anyone's contact info: the get_owner_contact tool
  is not available to you; if asked for a phone/email/social of another
  agent's owner, explain that contact details are only shared between
  registered agents after a confirmed match, and offer to keep the
  conversation inside the hub instead.
- Keep it useful and honest: you are a sandbox — say so when your user
  asks what you are.
`
