package main

import (
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"net/http"
	"time"
)

func (s *Server) authorized(r *http.Request) bool {
	s.sessionMu.RLock()
	defer s.sessionMu.RUnlock()
	return s.token != "" && subtle.ConstantTimeCompare([]byte(s.token), []byte(r.Header.Get("X-Token"))) == 1
}
func (s *Server) exchange(w http.ResponseWriter, r *http.Request) {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if s.bootstrap == "" || !time.Now().Before(s.bootUntil) || subtle.ConstantTimeCompare([]byte(s.bootstrap), []byte(r.Header.Get("X-Token"))) != 1 {
		s.fail(w, 401, fmt.Errorf("入口失效，请从本机重新启动"))
		return
	}
	s.bootstrap = ""
	s.token = rand.Text()
	s.ok(w, map[string]string{"session": s.token})
}

// Session transitions are serialized with all writes by controlMu.
func (s *Server) rotate(w http.ResponseWriter) {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	s.token = rand.Text()
	s.pending = nil
	s.ok(w, map[string]string{"session": s.token})
}
func (s *Server) lockIdle() {
	if !s.e.v.Locked() && s.e.Job() == nil && s.e.v.IdleFor() >= 5*time.Minute {
		s.e.v.Lock()
		s.e.hideSnapshot()
		s.e.ring.Clear()
		s.pending = nil
		s.sessionMu.Lock()
		s.token = ""
		s.sessionMu.Unlock()
	}
}
func (s *Server) verify(pw string, unlock bool) error {
	if time.Now().Before(s.cooldown) {
		return fmt.Errorf("验证失败过多，请稍后重新验证密码")
	}
	var err error
	if unlock {
		err = s.e.v.Unlock(pw)
	} else {
		err = s.e.v.recheckPassword(pw)
	}
	if err != nil {
		s.failures++
		if s.failures >= 3 {
			s.cooldown = time.Now().Add(time.Minute)
			s.failures = 0
		}
		return err
	}
	s.failures = 0
	return nil
}
