package terminal

import (
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

const (
	commandPolicyHeader       = "X-TaskFlow-Terminal-Policy"
	commandPolicySubprotocol  = "taskflow.terminal.command-policy.v1"
	maxCommandPolicyHeader    = 4096
	auditPolicySubprotocol    = "taskflow.terminal.audit-policy.v1"
	auditPolicyChallenge      = "X-TaskFlow-Terminal-Audit-Challenge"
	auditPolicyChallengeBytes = 32
)

type commandPolicy struct {
	allow []*regexp.Regexp
	deny  []*regexp.Regexp
}

func offersSubprotocol(r *http.Request, protocol string) bool {
	for _, value := range r.Header.Values("Sec-WebSocket-Protocol") {
		for token := range strings.SplitSeq(value, ",") {
			if strings.TrimSpace(token) == protocol {
				return true
			}
		}
	}
	return false
}

func readAuditPolicyChallenge(r *http.Request) string {
	values := r.Header.Values(auditPolicyChallenge)
	if len(values) != 1 || len(values[0]) != base64.RawURLEncoding.EncodedLen(auditPolicyChallengeBytes) ||
		!offersSubprotocol(r, auditPolicySubprotocol) {
		return ""
	}
	if nonce, err := base64.RawURLEncoding.Strict().DecodeString(values[0]); err != nil || len(nonce) != auditPolicyChallengeBytes {
		return ""
	}
	return values[0]
}

func readCommandPolicy(r *http.Request) (*commandPolicy, error) {
	offered := offersSubprotocol(r, commandPolicySubprotocol)
	values := r.Header.Values(commandPolicyHeader)
	if !offered && len(values) == 0 {
		return nil, nil
	}
	if !offered || len(values) != 1 || len(values[0]) > maxCommandPolicyHeader {
		return nil, errors.New("invalid command policy handshake")
	}
	body, err := base64.RawURLEncoding.Strict().DecodeString(values[0])
	if err != nil {
		return nil, errors.New("invalid command policy encoding")
	}
	var rules struct {
		Allow []string `json:"allow"`
		Deny  []string `json:"deny"`
	}
	if err := json.Unmarshal(body, &rules, json.RejectUnknownMembers(true)); err != nil || len(rules.Allow)+len(rules.Deny) == 0 {
		return nil, errors.New("invalid command policy rules")
	}
	allow, err := compileCommandPatterns(rules.Allow)
	if err != nil {
		return nil, err
	}
	deny, err := compileCommandPatterns(rules.Deny)
	if err != nil {
		return nil, err
	}
	return &commandPolicy{allow: allow, deny: deny}, nil
}

func compileCommandPatterns(patterns []string) ([]*regexp.Regexp, error) {
	compiled := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		if strings.TrimSpace(pattern) == "" {
			return nil, errors.New("empty command policy pattern")
		}
		patternRE, err := regexp.Compile(pattern)
		if err != nil {
			return nil, errors.New("invalid command policy pattern")
		}
		compiled = append(compiled, patternRE)
	}
	return compiled, nil
}

func (p *commandPolicy) allows(command string) bool {
	if p == nil {
		return true
	}
	for _, pattern := range p.deny {
		if pattern.MatchString(command) {
			return false
		}
	}
	for _, pattern := range p.allow {
		if pattern.MatchString(command) {
			return true
		}
	}
	return len(p.allow) == 0
}
