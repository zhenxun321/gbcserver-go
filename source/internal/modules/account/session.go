package account

import (
	"strings"
	"sync"
	"time"
)

const maxTotalSessions = 20000

type webSession struct {
	username string
	expires  time.Time
}

// SessionStore 是并发安全的内存会话存储，支持按用户上限与全局上限淘汰。
type SessionStore struct {
	mu       sync.RWMutex
	sessions map[string]webSession
}

// NewSessionStore 创建一个新的内存会话存储。
func NewSessionStore() *SessionStore {
	return &SessionStore{sessions: make(map[string]webSession)}
}

// Put 写入会话（不限制单用户并发数）。
func (s *SessionStore) Put(id, username string, expires time.Time) {
	s.PutWithLimit(id, username, expires, 0)
}

// PutWithLimit 写入会话，并在超过单用户上限或全局上限时淘汰最早过期会话。
func (s *SessionStore) PutWithLimit(id, username string, expires time.Time, maxPerUser int) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if maxPerUser > 0 && username != "" {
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

// Get 读取有效会话并按需惰性清理过期会话。
func (s *SessionStore) Get(id string) (string, bool) {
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

// Delete 删除指定会话 ID。
func (s *SessionStore) Delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, id)
}

// DeleteExcept 保留指定会话 ID，清除其余全部会话。
func (s *SessionStore) DeleteExcept(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for sessionID := range s.sessions {
		if sessionID != id {
			delete(s.sessions, sessionID)
		}
	}
}

// DeleteUser 清除指定用户的全部活跃会话。
func (s *SessionStore) DeleteUser(username string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, session := range s.sessions {
		if strings.EqualFold(session.username, username) {
			delete(s.sessions, id)
		}
	}
}

// Prune 清理在 now 之前或恰好到期的全部会话，返回清理条数。
func (s *SessionStore) Prune(now time.Time) int {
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

// Len 返回当前内存中的会话总数。
func (s *SessionStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.sessions)
}
