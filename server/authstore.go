package main

import (
	"errors"
	"log"
	"slices"
	"sort"
	"strings"
	"time"

	"kvm-center/internal/models"
)

// sessionLifetime is the sliding idle-timeout window: a session stays valid
// for this long after its last authenticated request. Industry-standard for
// admin tools: long enough to survive a browser restart, short enough that
// an abandoned session eventually expires. Sliding means active users never
// get logged out unexpectedly.
const sessionLifetime = 7 * 24 * time.Hour

// sessionsPerUser is how many sessions one account can have. The store holds
// sessionAdmissionMax of all accounts together: without a limit for each, a
// script that signs in for every request keeps everybody else out.
const sessionsPerUser = 100

// ── Users ───────────────────────────────────────────────────────────

func (s *Store) UserCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.users)
}

func (s *Store) GetUserByID(id string) *models.User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if u, ok := s.users[id]; ok {
		cp := *u
		return &cp
	}
	return nil
}

func (s *Store) GetUserByUsername(username string) *models.User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u := s.lookupUserByUsernameLocked(username)
	if u == nil {
		return nil
	}
	cp := *u
	return &cp
}

func (s *Store) lookupUserByUsernameLocked(username string) *models.User {
	lc := strings.ToLower(username)
	for _, u := range s.users {
		if strings.ToLower(u.Username) == lc {
			return u
		}
	}
	return nil
}

func (s *Store) ListUsers() []*models.User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*models.User, 0, len(s.users))
	for _, u := range s.users {
		cp := *u
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Username) < strings.ToLower(out[j].Username)
	})
	return out
}

func (s *Store) CreateUser(u *models.User) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createUserLocked(u)
}

// CreateFirstUser reports false, and creates nothing, when a user exists. Two
// first registrations at the same time must not both become administrator.
func (s *Store) CreateFirstUser(u *models.User) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.users) > 0 {
		return false, nil
	}
	return true, s.createUserLocked(u)
}

func (s *Store) createUserLocked(u *models.User) error {
	if u.Username == "" {
		return errors.New("username required")
	}
	if s.lookupUserByUsernameLocked(u.Username) != nil {
		return errors.New("username already exists")
	}
	if u.ID == "" {
		u.ID = newID("user")
	}
	if u.CreatedAt.IsZero() {
		u.CreatedAt = time.Now()
	}
	stored := *u // the caller goes on reading its own
	s.users[u.ID] = &stored
	return nil
}

func (s *Store) UpdateUser(id string, mutate func(*models.User) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id]
	if !ok {
		return errors.New("user not found")
	}
	return mutate(u)
}

func (s *Store) DeleteUser(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.users[id]; !ok {
		return errors.New("user not found")
	}
	delete(s.users, id)
	// Clean up any active sessions for this user.
	for tok, sess := range s.sessions {
		if sess.UserID == id {
			delete(s.sessions, tok)
		}
	}
	return nil
}

// ── Groups ──────────────────────────────────────────────────────────

func (s *Store) ListGroups() []*models.Group {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*models.Group, 0, len(s.groups))
	for _, g := range s.groups {
		cp := *g
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func (s *Store) CreateGroup(g *models.Group) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkGroupNameLocked(g); err != nil {
		return err
	}
	if g.ID == "" {
		g.ID = newID("group")
	}
	if g.CreatedAt.IsZero() {
		g.CreatedAt = time.Now()
	}
	stored := *g
	s.groups[g.ID] = &stored
	return nil
}

func (s *Store) checkGroupNameLocked(g *models.Group) error {
	if g.Name == "" {
		return errors.New("name required")
	}
	for id, existing := range s.groups {
		if id != g.ID && strings.EqualFold(existing.Name, g.Name) {
			return errors.New("group name already exists")
		}
	}
	return nil
}

func (s *Store) UpdateGroup(id string, mutate func(*models.Group) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.groups[id]
	if !ok {
		return errors.New("group not found")
	}
	changed := *g
	if err := mutate(&changed); err != nil {
		return err
	}
	if changed.Name != g.Name {
		if err := s.checkGroupNameLocked(&changed); err != nil {
			return err
		}
	}
	*g = changed
	return nil
}

// GroupMembers returns the users currently belonging to groupID, sorted by
// username. The slice contains copies — callers can mutate without affecting
// the store.
func (s *Store) GroupMembers(groupID string) []*models.User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*models.User
	for _, u := range s.users {
		for _, gid := range u.GroupIDs {
			if gid == groupID {
				cp := *u
				out = append(out, &cp)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Username) < strings.ToLower(out[j].Username)
	})
	return out
}

// GroupMemberCounts returns a map[groupID]count for every group present in
// the store. Computed in one pass over the user table so a list view can
// render counts without N+1 walks.
func (s *Store) GroupMemberCounts() map[string]int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	counts := make(map[string]int, len(s.groups))
	for gid := range s.groups {
		counts[gid] = 0
	}
	for _, u := range s.users {
		// Match GroupMembers even when a record repeats a group ID.
		seen := make(map[string]struct{}, len(u.GroupIDs))
		for _, gid := range u.GroupIDs {
			if _, duplicate := seen[gid]; duplicate {
				continue
			}
			seen[gid] = struct{}{}
			counts[gid]++
		}
	}
	return counts
}

// SetGroupMembers replaces the membership of groupID with exactly the set of
// userIDs given. Returns the diff (added, removed) for the audit log. The
// caller's user-id allow-list is enforced upstream — this method just
// performs the mutation and trusts the caller.
func (s *Store) SetGroupMembers(groupID string, userIDs []string) (added, removed []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.groups[groupID]; !ok {
		return nil, nil, errors.New("group not found")
	}
	want := make(map[string]struct{}, len(userIDs))
	for _, uid := range userIDs {
		if _, ok := s.users[uid]; !ok {
			return nil, nil, errors.New("user not found: " + uid)
		}
		want[uid] = struct{}{}
	}
	for uid, u := range s.users {
		_, shouldBeMember := want[uid]
		isMember := false
		for _, gid := range u.GroupIDs {
			if gid == groupID {
				isMember = true
				break
			}
		}
		if shouldBeMember && !isMember {
			u.GroupIDs = append(u.GroupIDs, groupID)
			added = append(added, uid)
		} else if !shouldBeMember && isMember {
			u.GroupIDs = without(u.GroupIDs, groupID)
			removed = append(removed, uid)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed, nil
}

// without returns ids without id. The list itself stays as it is: copies of the
// user or group that are in use elsewhere share it.
func without(ids []string, id string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(other string) bool { return other == id })
}

func (s *Store) DeleteGroup(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.groups[id]; !ok {
		return errors.New("group not found")
	}
	delete(s.groups, id)
	// Remove this group from any users' membership lists.
	for _, u := range s.users {
		u.GroupIDs = without(u.GroupIDs, id)
	}
	return nil
}

// ── Roles ───────────────────────────────────────────────────────────

func (s *Store) ListRoles() []*models.Role {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*models.Role, 0, len(s.roles))
	for _, r := range s.roles {
		cp := *r
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].BuiltIn != out[j].BuiltIn {
			return out[i].BuiltIn // built-ins first
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func (s *Store) CreateRole(r *models.Role) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkRoleNameLocked(r); err != nil {
		return err
	}
	if r.ID == "" {
		r.ID = newID("role")
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	r.BuiltIn = false
	stored := *r
	s.roles[r.ID] = &stored
	return nil
}

func (s *Store) checkRoleNameLocked(r *models.Role) error {
	if r.Name == "" {
		return errors.New("name required")
	}
	for id, existing := range s.roles {
		if id != r.ID && strings.EqualFold(existing.Name, r.Name) {
			return errors.New("role name already exists")
		}
	}
	return nil
}

func (s *Store) UpdateRole(id string, mutate func(*models.Role) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.roles[id]
	if !ok {
		return errors.New("role not found")
	}
	if r.BuiltIn {
		return errors.New("built-in roles cannot be modified")
	}
	changed := *r
	if err := mutate(&changed); err != nil {
		return err
	}
	if changed.Name != r.Name {
		if err := s.checkRoleNameLocked(&changed); err != nil {
			return err
		}
	}
	*r = changed
	return nil
}

func (s *Store) DeleteRole(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.roles[id]
	if !ok {
		return errors.New("role not found")
	}
	if r.BuiltIn {
		return errors.New("built-in roles cannot be deleted")
	}
	delete(s.roles, id)
	// Remove from any users / groups referencing it.
	for _, u := range s.users {
		u.RoleIDs = without(u.RoleIDs, id)
	}
	for _, g := range s.groups {
		g.RoleIDs = without(g.RoleIDs, id)
	}
	return nil
}

// ── Sessions ────────────────────────────────────────────────────────

func (s *Store) CreateSession(userID, userAgent string) (*models.Session, error) {
	userAgent = strings.ToValidUTF8(userAgent[:min(len(userAgent), 512)], "") // the browser can send anything
	tok, err := newSessionToken()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	sess := &models.Session{
		Token:     tok,
		UserID:    userID,
		CreatedAt: now,
		ExpiresAt: now.Add(sessionLifetime),
		UserAgent: userAgent,
	}
	if err := validateSession(sess); err != nil {
		return nil, err
	}
	before := s.GetUserByID(userID)
	if err := s.fitsBackup(func(d *persistData) {
		if d.Sessions == nil {
			d.Sessions = map[string]*models.Session{}
		}
		d.Sessions[tok] = sess
	}); err != nil {
		// Data that cannot be backed up even without this session, such as a
		// very large inventory, must not keep everybody out.
		if transientDatabaseError(err) || s.fitsBackup(func(*persistData) {}) == nil {
			return nil, err
		}
		log.Printf("sessions: the data cannot be backed up: %v", err)
	}
	if err := s.addSession(*sess, before); err != nil {
		return nil, err
	}
	return sess, nil
}

// addSession stores a session of the account as it was when its owner signed
// in: a session must not outlive a new password or a disabled account.
func (s *Store) addSession(sess models.Session, owner *models.User) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[sess.UserID]
	if owner != nil && (u == nil || u.PasswordHash != owner.PasswordHash || u.Enabled != owner.Enabled) {
		return errors.New("the account was changed during the sign-in; try again")
	}
	if _, exists := s.sessions[sess.Token]; exists {
		return errors.New("session identity collision")
	}
	s.endSurplusSessionsLocked(sess)
	if len(s.sessions) >= sessionAdmissionMax {
		return errors.New("session admission exceeds bound")
	}
	s.sessions[sess.Token] = &sess
	if u != nil {
		u.LastLoginAt = sess.CreatedAt
	}
	return nil
}

// endSurplusSessionsLocked makes room for a new session of an account that has
// sessionsPerUser of them. Those of the same program end first, the longest
// unused before the others, so that a script ends its own and not the browser's.
func (s *Store) endSurplusSessionsLocked(next models.Session) {
	var own []*models.Session
	for _, sess := range s.sessions {
		if sess.UserID == next.UserID {
			own = append(own, sess)
		}
	}
	if len(own) < sessionsPerUser {
		return
	}
	slices.SortFunc(own, func(a, b *models.Session) int {
		if same := a.UserAgent == next.UserAgent; same != (b.UserAgent == next.UserAgent) {
			if same {
				return -1
			}
			return 1
		}
		return a.ExpiresAt.Compare(b.ExpiresAt)
	})
	for _, sess := range own[:len(own)-sessionsPerUser+1] {
		delete(s.sessions, sess.Token)
	}
}

func (s *Store) GetSession(token string) *models.Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[token]
	if !ok {
		return nil
	}
	if !time.Now().Before(sess.ExpiresAt) {
		return nil
	}
	cp := *sess
	return &cp
}

// TouchSession slides the expiration forward when more than half the
// lifetime has been consumed. Returns the (possibly updated) session, or
// nil if it no longer exists. Safe to call on every authenticated request.
func (s *Store) TouchSession(token string) *models.Session {
	s.mu.Lock()
	changed := false
	defer func() {
		s.mu.Unlock()
		if changed {
			s.AsyncSave()
		}
	}()
	sess, ok := s.sessions[token]
	if !ok {
		return nil
	}
	now := time.Now()
	if !now.Before(sess.ExpiresAt) {
		delete(s.sessions, token)
		changed = true
		return nil
	}
	// Only extend when less than half the window remains — avoids a write
	// on every single request.
	if sess.ExpiresAt.Sub(now) < sessionLifetime/2 {
		sess.ExpiresAt = now.Add(sessionLifetime)
		changed = true
	}
	cp := *sess
	return &cp
}

func (s *Store) DeleteSession(token string) {
	s.mu.Lock()
	_, existed := s.sessions[token]
	delete(s.sessions, token)
	s.mu.Unlock()
	if existed {
		s.AsyncSave()
	}
}

// DeleteUserSessions signs a user out everywhere except in the session with
// the token keep.
func (s *Store) DeleteUserSessions(userID, keep string) {
	s.mu.Lock()
	changed := false
	for tok, sess := range s.sessions {
		if sess.UserID == userID && tok != keep {
			delete(s.sessions, tok)
			changed = true
		}
	}
	s.mu.Unlock()
	if changed {
		s.AsyncSave()
	}
}

// PurgeExpiredSessions is called periodically by a background goroutine.
func (s *Store) PurgeExpiredSessions() {
	s.mu.Lock()
	changed := false
	defer func() {
		s.mu.Unlock()
		if changed {
			s.AsyncSave()
		}
	}()
	now := time.Now()
	for tok, sess := range s.sessions {
		if !now.Before(sess.ExpiresAt) {
			delete(s.sessions, tok)
			changed = true
		}
	}
}
