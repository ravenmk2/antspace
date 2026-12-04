package identity

import (
	"context"
	"strings"
	"time"

	"github.com/ravenmk2/antspace/internal/platform/cryptox"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

// GeneralIdentificationPurpose is accepted by every identification-code consumer.
const GeneralIdentificationPurpose = "user_identification"

const identificationAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

type IdentificationStatus struct {
	Purpose   string    `json:"purpose" db:"purpose"`
	ExpiresAt time.Time `json:"expires_at" db:"expires_at"`
}

type IdentificationCode struct {
	IdentificationStatus
	Code string `json:"code"`
}

func (s *Service) RefreshIdentification(ctx context.Context, raw, purpose string) (IdentificationCode, *Auth, error) {
	var result IdentificationCode
	if purpose == "" {
		purpose = GeneralIdentificationPurpose
	}
	auth, err := s.BusinessAccess(ctx, raw, nil, func(tx Tx, a *Auth) error {
		if a.User.AccountType != "human" || s.IdentificationHash == nil {
			return httpx.E(403, "IDENTIFICATION_UNAVAILABLE", "当前账号无法生成识别码")
		}
		chars := cryptox.Random(12)
		for i, b := range chars {
			chars[i] = identificationAlphabet[b&31]
		}
		hash, err := s.IdentificationHash(string(chars))
		if err != nil {
			return err
		}
		result = IdentificationCode{
			Code:                 string(chars[:4]) + "-" + string(chars[4:8]) + "-" + string(chars[8:]),
			IdentificationStatus: IdentificationStatus{Purpose: purpose, ExpiresAt: s.now().UTC().Truncate(time.Millisecond).Add(10 * time.Minute)},
		}
		return tx.ReplaceIdentificationCode(a.User.ID, purpose, hash, result.ExpiresAt)
	})
	return result, auth, err
}

func (s *Service) CurrentIdentification(ctx context.Context, raw string) (*IdentificationStatus, *Auth, error) {
	var status *IdentificationStatus
	auth, err := s.BusinessAccess(ctx, raw, nil, func(tx Tx, a *Auth) error {
		var err error
		status, err = tx.CurrentIdentification(a.User.ID)
		return err
	})
	return status, auth, err
}

// RedeemIdentification runs apply and consumes the code in the caller's transaction.
// apply returns false for a binding conflict, leaving the code available to its owner.
func (s *Service) RedeemIdentification(tx Tx, purpose, code string, apply func(*User) (bool, error)) (bool, error) {
	code = strings.ToUpper(strings.ReplaceAll(code, "-", ""))
	if len(code) != 12 || strings.Trim(code, identificationAlphabet) != "" {
		return false, nil
	}
	if s.IdentificationHash == nil {
		return false, httpx.E(503, "IDENTIFICATION_UNAVAILABLE", "识别码服务尚未就绪")
	}
	hash, err := s.IdentificationHash(code)
	if err != nil {
		return false, err
	}
	id, err := tx.IdentificationUser(purpose, hash)
	if err != nil || id == 0 {
		return false, err
	}
	users, err := tx.LockUsers([]uint64{id})
	if err != nil {
		return false, err
	}
	u := users[id]
	if u == nil || u.Status != "active" || u.DeletedAt != nil || u.AccountType != "human" {
		return false, nil
	}
	// Refresh takes the same user lock. Recheck the code and expiry after acquiring it.
	current, err := tx.IdentificationUser(purpose, hash)
	if err != nil || current != id {
		return false, err
	}
	accepted, err := apply(u)
	if err != nil || !accepted {
		return false, err
	}
	consumed, err := tx.ConsumeIdentificationCode(id, purpose, hash)
	if err == nil && !consumed {
		return false, httpx.E(409, "IDENTIFICATION_CHANGED", "识别码已变更，请重试")
	}
	return consumed, err
}
