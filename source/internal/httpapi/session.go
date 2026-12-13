package httpapi

import (
	"strings"
	"sync"
	"time"
)

type webSession struct {
	username string
	expires  time.Time
}

type sessionStore struct {
	mu       sync.RWMutex
	sessions map[string]webSession
}

func newSessionStore() *sessionStore {
	return &sessionStore{sessions: make(map[string]webSession)}
}

func (s *sessionStore) Put(id, username string, expires time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[id] = webSession{username: username, expires: expires}
}

func (s *sessionStore) Get(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	now := time.Now()
	s.mu.RLock()
	session, ok := s.sessions[id]
	s.mu.RUnlock()
	if !ok {
		return "", false
	}
	if !session.expires.After(now) {
		s.mu.Lock()
		if current, exists := s.sessions[id]; exists && !current.expires.After(now) {
			delete(s.sessions, id)
		}
		s.mu.Unlock()
		return "", false
	}
	return session.username, true
}

func (s *sessionStore) Delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, id)
}

func (s *sessionStore) DeleteExcept(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for sessionID := range s.sessions {
		if sessionID != id {
			delete(s.sessions, sessionID)
		}
	}
}

func (s *sessionStore) DeleteUser(username string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, session := range s.sessions {
		if strings.EqualFold(session.username, username) {
			delete(s.sessions, id)
		}
	}
}

func (s *sessionStore) Prune(now time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := 0
	for id, session := range s.sessions {
		if !session.expires.After(now) {
			delete(s.sessions, id)
			removed++
		}
	}
	return removed
}

func (s *sessionStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.sessions)
}
