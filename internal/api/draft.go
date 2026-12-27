package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/danielgtaylor/huma/v2"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

// Draft is absent for an unrelated conflict (an apply already in progress).
type DraftConflict struct {
	huma.ErrorModel
	Draft *ReviewedDraft `json:"draft,omitempty"`
}

type draftReader interface {
	ReadDraft(needRows func([]byte) bool) ([]core.ConfigChange, error)
}

// Caller holds the apply lock. nil output means a supplied version matched.
// Only a process-local key can reproduce a version from a guessed secret.
func (s *Server) readDraft(expected *string) (*ReviewOutput, error) {
	var version string
	var matched bool
	needRows := func(raw []byte) bool {
		version = s.signDraft(raw)
		matched = expected != nil && hmac.Equal([]byte(version), []byte(*expected))
		return !matched
	}
	var rows []core.ConfigChange
	if w, ok := s.writer(); ok {
		reader, ok := w.(draftReader)
		if !ok {
			return nil, core.ErrDraftUnreadable
		}
		var err error
		rows, err = reader.ReadDraft(needRows)
		if err != nil || version == "" {
			return nil, core.ErrDraftUnreadable
		}
	} else {
		needRows(nil)
	}
	if matched {
		return nil, nil
	}
	return &ReviewOutput{Body: ReviewedDraft{ChangesOutputBody: changesOutput(rows).Body.ChangesOutputBody, DraftVersion: version}}, nil
}

// A pointer would decode explicit null just like an omitted legacy field.
type draftVersion string

func (v *draftVersion) UnmarshalJSON(raw []byte) error {
	var value string
	if json.Unmarshal(raw, &value) != nil || len(value) != 64 {
		return errors.New("invalid draft version")
	}
	*v = draftVersion(value)
	return nil
}

type DiscardInput struct {
	Body *struct {
		DraftVersion draftVersion `json:"draft_version,omitempty" pattern:"^[0-9a-f]{64}$" doc:"Opaque version from GET /apply/changes. Omit only for legacy, unguarded discard."`
	}
}

func (s *Server) reviewCheck(want draftVersion) func() error {
	var check func() error
	if version := string(want); version != "" {
		check = func() error {
			latest, err := s.readDraft(&version)
			if err != nil {
				return err
			}
			if latest != nil {
				return &DraftConflict{
					ErrorModel: huma.ErrorModel{Status: 409, Title: "Conflict", Detail: "The draft changed. Review it before continuing."},
					Draft:      &latest.Body,
				}
			}
			return nil
		}
	}

	return check
}

func (s *Server) signDraft(raw []byte) string {
	mac := hmac.New(sha256.New, s.draftKey[:])
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil))
}
