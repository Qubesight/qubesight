// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// lookupSSOUser fetches the account by its stable identity. If there is a database it is the source (changes such as disabling may have been made on another
// replica); the cache is refreshed. If there is no account it returns (nil, nil).
func (s *SessionStore) lookupSSOUser(uid string) (*User, error) {
	db := s.getDB()
	if db == nil {
		return s.lookupUserByID(uid), nil
	}
	du, err := scanUser(db.QueryRow(`SELECT `+userColumns+` FROM auth_users WHERE id = $1`, uid))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("hesap okunamadı: %w", err)
	}
	out := du.clone() // copied BEFORE being put in the cache: after it is put, another request may change the record under the lock, and copying without the lock would be a data race
	s.cacheUser(du)
	return out, nil
}

// cacheUser puts an account read from the database in the in-memory cache (it drops the old record that stands with the same identity under another name). The pointer put in is now shared:
// the caller must NOT read/change it (it must take the copy before putting it in).
func (s *SessionStore) cacheUser(u *User) {
	key := strings.ToLower(u.Username)
	s.mu.Lock()
	for k, cur := range s.users {
		if cur.ID == u.ID && k != key {
			delete(s.users, k)
		}
	}
	s.users[key] = u
	s.mu.Unlock()
}

// authoritativeUserByName fetches the account that holds the user name. If there is a database it is the source: an in-memory record that is not there means it was deleted on another
// replica and is dropped (a stale record must not prevent the re-creation of a deleted account or make the name needlessly "conflict").
func (s *SessionStore) authoritativeUserByName(username string) (*User, error) {
	db := s.getDB()
	if db == nil {
		return s.lookupUser(username), nil
	}
	du, err := scanUser(db.QueryRow(`SELECT `+userColumns+` FROM auth_users WHERE LOWER(username) = LOWER($1)`, username))
	if errors.Is(err, sql.ErrNoRows) {
		s.mu.Lock()
		delete(s.users, strings.ToLower(strings.TrimSpace(username)))
		s.mu.Unlock()
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("hesap okunamadı: %w", err)
	}
	out := du.clone() // see lookupSSOUser: copy before putting it in the cache
	s.cacheUser(du)
	return out, nil
}
