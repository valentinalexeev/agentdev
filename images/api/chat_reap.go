package main

// Chat session cleanup (#568).
//
// Remove: a person removes an ended session from the console list (POST /api/sessions/{id}/remove), or all their
// ended sessions at once (POST /api/sessions/remove-ended). Only the person who started a session may remove it;
// admins (ADMIN_GROUP) may remove any, and with {"all": true} every ended session they can see. A live session is
// never removed: end it first. The row and its transcript stay in Postgres (chat_events is append-only, the audit
// trail) until chat_prune() deletes them after CHAT_RETENTION_DAYS; the API answers "no such session" for it.
//
// Reaper (reapOnce, every chatReapEvery): two checks, both idempotent and both through the existing paths
// (finish, StopSession):
//   - a session that is not ended, whose session server never sent an event (last_seq 0) and whose pod is not ready
//     CHAT_START_TIMEOUT_SECONDS after the start is ended with the reason "start-failed" and its Job is deleted. A
//     session whose server answered once is never touched here: its own idle and maximum time end it.
//   - a console chat Job of a session that ended more than CHAT_REAP_GRACE_SECONDS ago is deleted (with its pod,
//     background propagation). A Job of a session that is not ended, or that the store does not know, stays.
// The pod's end is seen by the pump: a chat container that exited counts as a gone session (chat_kube.go).

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"
)

var chatReapEvery = time.Minute

const (
	defaultChatStartTimeout = 5 * time.Minute
	defaultChatReapGrace    = 2 * time.Minute
)

func (c *chatAPI) startTimeout() time.Duration {
	if c.cfg.StartTimeout > 0 {
		return c.cfg.StartTimeout
	}
	return defaultChatStartTimeout
}

func (c *chatAPI) reapGrace() time.Duration {
	if c.cfg.ReapGrace > 0 {
		return c.cfg.ReapGrace
	}
	return defaultChatReapGrace
}

// canRemove: the session ended, and the caller started it or is an admin.
func (c *chatAPI) canRemove(id *identity, s *chatSession) bool {
	if id == nil || s.EndedAt == nil {
		return false
	}
	if c.w.isAdmin(id) {
		return true
	}
	u := forgeUserOf(id, s.Forge)
	return u != "" && u == s.StartedBy
}

func (c *chatAPI) viewFor(r *http.Request, s chatSession, p perm) sessionView {
	v := c.view(s, p)
	v.CanRemove = c.canRemove(c.ident(r), &s)
	return v
}

func (c *chatAPI) remove(rw http.ResponseWriter, r *http.Request) {
	const action = "chat-remove"
	s, _, err := c.session(r, permRead)
	if err != nil {
		c.fail(rw, r, action, s, err, nil)
		return
	}
	id := c.ident(r)
	switch {
	case s.EndedAt == nil:
		err = &httpErr{http.StatusConflict, "invalid", "the session is live; end it first"}
	case !c.canRemove(id, s):
		err = denied("only the person who started the session or an administrator can remove it")
	}
	if err != nil {
		c.fail(rw, r, action, s, err, nil)
		return
	}
	if _, err := c.store.RemoveSessions(r.Context(), []string{s.ID}, c.w.who(id).Username, c.nowFn()); err != nil {
		c.fail(rw, r, action, s, err, nil)
		return
	}
	c.auditChat(r, action, s, "ok", "", nil)
	writeJSON(rw, http.StatusOK, map[string]any{"removed": 1})
}

func (c *chatAPI) removeEnded(rw http.ResponseWriter, r *http.Request) {
	const action = "chat-remove-ended"
	var req struct {
		All bool `json:"all"`
	}
	if r.ContentLength != 0 {
		m, err := decodeObject(r)
		if err != nil {
			c.fail(rw, r, action, nil, err, nil)
			return
		}
		for k := range m {
			if k != "all" {
				c.fail(rw, r, action, nil, invalid(`unknown field (allowed: "all")`), nil)
				return
			}
		}
		if m["all"] != nil && json.Unmarshal(m["all"], &req.All) != nil {
			c.fail(rw, r, action, nil, invalid(`"all" must be true or false`), nil)
			return
		}
	}
	id := c.ident(r)
	if req.All && !c.w.isAdmin(id) {
		c.fail(rw, r, action, nil, denied("only an administrator can remove the ended sessions of everyone"), map[string]bool{"all": true})
		return
	}
	list, err := c.store.ListSessions(r.Context(), c.nowFn().Add(-c.cfg.Retention))
	if err != nil {
		c.fail(rw, r, action, nil, err, nil)
		return
	}
	cache := map[string]perm{}
	ids := []string{}
	for i := range list {
		s := &list[i]
		if s.EndedAt == nil {
			continue
		}
		if !req.All {
			if u := forgeUserOf(id, s.Forge); u == "" || u != s.StartedBy {
				continue
			}
		}
		k := s.Forge + "\x00" + s.Repo
		p, ok := cache[k]
		if !ok {
			p = c.access(r.Context(), id, s)
			cache[k] = p
		}
		if p >= permRead { // only what the caller can see (the scope of the list)
			ids = append(ids, s.ID)
		}
	}
	n, err := c.store.RemoveSessions(r.Context(), ids, c.w.who(id).Username, c.nowFn())
	if err != nil {
		c.fail(rw, r, action, nil, err, nil)
		return
	}
	c.auditChat(r, action, nil, "ok", "", map[string]any{"all": req.All, "removed": n})
	writeJSON(rw, http.StatusOK, map[string]any{"removed": n})
}

// reapLoop runs reapOnce every chatReapEvery until the API stops.
func (c *chatAPI) reapLoop() {
	for {
		c.reapOnce(c.ctx)
		if !sleepCtx(c.ctx, chatReapEvery) {
			return
		}
	}
}

// reapOnce ends stuck starts and deletes the Jobs of ended sessions. It gives the counts (tests).
func (c *chatAPI) reapOnce(ctx context.Context) (stuck, jobs int) {
	at := c.nowFn()
	list, err := c.store.ListSessions(ctx, at.Add(-24*time.Hour))
	if err != nil {
		log.Printf("chat reaper: list sessions: %v", err)
		return
	}
	for _, s := range list {
		if s.EndedAt != nil || s.LastSeq > 0 || at.Sub(s.StartedAt) < c.startTimeout() {
			continue
		}
		// a ready pod is about to be read by the pump: leave it; errChatGone ends it below as start-failed too
		if addr, err := c.cluster.SessionAddr(ctx, s.ID); err == nil && addr != "" {
			continue
		} else if err != nil && !errors.Is(err, errChatGone) {
			log.Printf("chat reaper: session %s: %v", s.ID, err)
			continue
		}
		if err := c.cluster.StopSession(ctx, s.ID); err != nil && !errors.Is(err, errChatGone) {
			log.Printf("chat reaper: stop %s: %v", s.ID, err)
			continue
		}
		c.appendAPI(s.ID, "end", "", map[string]string{"reason": "start-failed"})
		c.finish(s.ID, "start-failed")
		log.Printf("chat reaper: session %s did not start in %s: ended (start-failed), Job deleted", s.ID, c.startTimeout())
		stuck++
	}
	js, err := c.cluster.SessionJobs(ctx)
	if err != nil {
		log.Printf("chat reaper: list Jobs: %v", err)
		return
	}
	for _, j := range js {
		s, err := c.store.GetSession(ctx, j.ID)
		if err != nil || s.EndedAt == nil || at.Sub(*s.EndedAt) < c.reapGrace() {
			continue // unknown, live or just ended: never touched
		}
		if err := c.cluster.StopSession(ctx, j.ID); err != nil {
			if !errors.Is(err, errChatGone) {
				log.Printf("chat reaper: delete Job %s: %v", j.ID, err)
			}
			continue
		}
		log.Printf("chat reaper: deleted the leftover Job of ended session %s (%s)", j.ID, s.EndedReason)
		jobs++
	}
	return
}
