package platformlifecycle

import (
	"net/mail"

	"github.com/google/uuid"
)

const InstallerEmailPath = "/internal/platform/v1/installer-email"

type InstallerEmail struct {
	Installation uuid.UUID `json:"installation_id"`
	Integration  uuid.UUID `json:"integration_id"`
	Account      int64     `json:"amo_account_id"`
	Generation   int64     `json:"generation"`
	User         int64     `json:"amo_user_id"`
	Email        string    `json:"email"`
}

func ValidInstallerEmail(email string) bool {
	if len(email) > 320 {
		return false
	}
	address, err := mail.ParseAddress(email)
	return err == nil && address.Address == email
}

func (input InstallerEmail) Valid() bool {
	return input.Installation != uuid.Nil && input.Integration != uuid.Nil &&
		input.Account > 0 && input.Generation > 0 && input.Generation <= MaxPosition &&
		input.User > 0 && ValidInstallerEmail(input.Email)
}
