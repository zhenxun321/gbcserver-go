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

const maxTotalSessions = 20000

func (s *sessionStore) Put(id, username string, expires time.Time) {
	s.PutWithLimit(id, username, expires, 0)
}

func (s *sessionStore) PutWithLimit(id, username string, expires time.Time, maxPerUser int) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if maxPerUser > 0 && username != "" {
		// 先清理过期会话，再按到期时间淘汰同一用户的最早会话。
		userIDs := make([]string, 0, maxPerUser+1)
		for existingID, sess := range s.sessions {
			if !sess.expires.After(now) {
				delete(s.sessions, existingID)
				continue
			}
			if existingID != id && strings.EqualFold(sess.username, username) {
				userIDs = append(userIDs, existingID)
			}
		}
		for len(userIDs) >= maxPerUser {
			oldestIdx := 0
			for i := 1; i < len(userIDs); i++ {
				if s.sessions[userIDs[i]].expires.Before(s.sessions[userIDs[oldestIdx]].expires) {
					oldestIdx = i
				}
			}
			delete(s.sessions, userIDs[oldestIdx])
			userIDs = append(userIDs[:oldestIdx], userIDs[oldestIdx+1:]...)
		}
	}
	if len(s.sessions) >= maxTotalSessions {
		for existingID, sess := range s.sessions {
			if !sess.expires.After(now) {
				delete(s.sessions, existingID)
			}
		}
		for len(s.sessions) >= maxTotalSessions {
			var oldestID string
			var oldestExp time.Time
			for existingID, sess := range s.sessions {
				if oldestID == "" || sess.expires.Before(oldestExp) {
					oldestID = existingID
					oldestExp = sess.expires
				}
			}
			if oldestID == "" {
				break
			}
			delete(s.sessions, oldestID)
		}
	}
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
