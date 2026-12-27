package httpapi

import "gbcserver/source/internal/modules/account"

type sessionStore = account.SessionStore

var newSessionStore = account.NewSessionStore
