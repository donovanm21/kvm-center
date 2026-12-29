package main

import (
	"fmt"
	"log"
	"slices"

	"kvm-center/internal/models"
)

const recoveryAdminName = "admin"

// recoverAdmin gives somebody who can restart the server a way back in: the
// account "admin" gets a new password, the administrator role and no second
// factor. It is created if it does not exist. Its sessions end.
func recoverAdmin(store *Store) (password string, err error) {
	if password, err = randHex(12); err != nil {
		return "", err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return "", err
	}
	u := store.GetUserByUsername(recoveryAdminName)
	if u == nil {
		u = &models.User{Username: recoveryAdminName, Enabled: true}
		if err := store.CreateUser(u); err != nil {
			return "", err
		}
	}
	if err := store.UpdateUser(u.ID, func(x *models.User) error {
		x.PasswordHash, x.Enabled = hash, true
		x.TOTPEnabled, x.TOTPSecret = false, ""
		if !slices.Contains(x.RoleIDs, "role_admin") {
			x.RoleIDs = append(slices.Clone(x.RoleIDs), "role_admin")
		}
		return nil
	}); err != nil {
		return "", err
	}
	store.DeleteUserSessions(u.ID, "")
	auditSystem(store, AuditUserUpdate, "user/"+u.ID, map[string]string{"username": u.Username, "via": "-recovery-admin"}, true, "")
	if err := store.SaveChecked(); err != nil {
		return "", fmt.Errorf("the new password was not saved: %w", err)
	}
	return password, nil
}

// runAdminRecovery does it at the start and prints the password once.
func runAdminRecovery(store *Store) {
	password, err := recoverAdmin(store)
	if err != nil {
		log.Fatalf("recovery-admin: %v", err)
	}
	log.Printf("recovery-admin: sign in as %q with the password %s, change it, and start the server without -recovery-admin (KVM_CENTER_RECOVERY_ADMIN): each start with it sets a new password", recoveryAdminName, password)
}
