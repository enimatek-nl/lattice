package service

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
	"golang.org/x/crypto/bcrypt"
)

// Device describes a client device of a user.
type Device struct {
	DeviceID     string `json:"device_id"`
	DisplayName  string `json:"display_name,omitempty"`
	LastActiveTS int64  `json:"last_active_ts"`
	LastActiveIP string `json:"last_active_ip,omitempty"`
}

// ListDevices returns the devices of a user.
func (s *Service) ListDevices(ctx context.Context, userID string) ([]Device, error) {
	devices, err := s.db.DeviceRepo.List(userID)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	out := make([]Device, 0, len(devices))
	for _, device := range devices {
		out = append(out, Device{
			DeviceID:     device.DeviceID,
			DisplayName:  device.DisplayName,
			LastActiveTS: device.LastActiveTS,
			LastActiveIP: device.LastActiveIP,
		})
	}
	return out, nil
}

// DeviceByID returns a single device.
func (s *Service) DeviceByID(ctx context.Context, userID, deviceID string) (*Device, error) {
	device, err := s.db.DeviceRepo.Get(userID, deviceID)
	if err != nil {
		if persist.IsNotFound(err) {
			return nil, matrix.ErrNotFound("no such device %s", deviceID)
		}
		return nil, matrix.ErrInternal(err)
	}
	return &Device{
		DeviceID:     device.DeviceID,
		DisplayName:  device.DisplayName,
		LastActiveTS: device.LastActiveTS,
		LastActiveIP: device.LastActiveIP,
	}, nil
}

// UpdateDevice renames a device.
func (s *Service) UpdateDevice(ctx context.Context, userID, deviceID, displayName string) error {
	device, err := s.db.DeviceRepo.Get(userID, deviceID)
	if err != nil {
		if persist.IsNotFound(err) {
			return matrix.ErrNotFound("no such device %s", deviceID)
		}
		return matrix.ErrInternal(err)
	}
	device.DisplayName = displayName
	if err := s.db.DeviceRepo.Save(device); err != nil {
		return matrix.ErrInternal(err)
	}
	// The name a device shows its owner is part of the device list, and the specification
	// names a change to it as a reason to tell the other servers in the rooms this user is in.
	// A client that renames a device is doing the thing a peer's trust decision is made from -
	// "this is Alice's laptop" - and a peer that never hears about it is encrypting to a device
	// it describes by a name that no longer exists.
	return s.recordDeviceListChange(ctx, persist.DeviceListChanged, userID, deviceID)
}

// DeleteDevices removes devices and their sessions. Unknown device IDs are
// reported in the result so clients can reconcile their state.
func (s *Service) DeleteDevices(ctx context.Context, userID string, deviceIDs []string, auth matrix.Object) (map[string]matrix.Object, error) {
	if err := s.checkAuthFlow(ctx, auth, matrix.LocalpartOf(userID)); err != nil {
		return nil, err
	}
	result := map[string]matrix.Object{}
	for _, deviceID := range deviceIDs {
		if deviceID == "" {
			continue
		}
		if _, err := s.db.DeviceRepo.Get(userID, deviceID); err != nil {
			if persist.IsNotFound(err) {
				result[deviceID] = matrix.Object{
					"errcode": matrix.ErrCodeNotFound,
					"error":   "No device with that ID",
				}
				continue
			}
			return nil, matrix.ErrInternal(err)
		}
		if err := s.db.DeviceRepo.Delete(userID, deviceID); err != nil {
			return nil, matrix.ErrInternal(err)
		}
		if err := s.db.SessionRepo.DeleteByDevice(userID, deviceID); err != nil {
			return nil, matrix.ErrInternal(err)
		}
		// A deleted device must stop collecting end-to-end keys, or other devices
		// keep encrypting for a session that no longer exists.
		if err := s.DropDeviceKeys(ctx, userID, deviceID); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// DeleteDevice removes a single device and its sessions.
func (s *Service) DeleteDevice(ctx context.Context, userID, deviceID string, auth matrix.Object) error {
	// The same rule as the bulk endpoint: deleting a device is a destructive act on an
	// account, and the access token alone does not show that whoever asks knows the
	// password. A device whose session was stolen is exactly the device whose removal
	// an attacker would try first.
	if err := s.checkAuthFlow(ctx, auth, matrix.LocalpartOf(userID)); err != nil {
		return err
	}
	if _, err := s.db.DeviceRepo.Get(userID, deviceID); err != nil {
		if persist.IsNotFound(err) {
			return matrix.ErrNotFound("no such device %s", deviceID)
		}
		return matrix.ErrInternal(err)
	}
	if err := s.db.DeviceRepo.Delete(userID, deviceID); err != nil {
		return matrix.ErrInternal(err)
	}
	if err := s.db.SessionRepo.DeleteByDevice(userID, deviceID); err != nil {
		return matrix.ErrInternal(err)
	}
	return s.DropDeviceKeys(ctx, userID, deviceID)
}

// ChangePassword replaces the password of an account and revokes the sessions of
// every device except the one that asked.
//
// The session that made the request survives because the person who just proved
// they know the old password is the one person this action is not meant to lock
// out; a client that changes its own password and is immediately logged out cannot
// finish the change, and ends up looking like the server lost the account.
// logoutDevices=false keeps the other sessions too, which is what a user with a
// second device that is currently offline asks for.
func (s *Service) ChangePassword(ctx context.Context, userID, deviceID, oldPassword, newPassword string, logoutDevices *bool, auth matrix.Object) error {
	user, err := s.db.UserRepo.GetByID(userID)
	if err != nil {
		return matrix.ErrUnknownToken(false)
	}
	// The endpoint uses the User-Interactive Auth API. A request that carries no
	// credentials is the first step of that exchange and is answered with the challenge —
	// 401, the flows, a session — because that is what a client sends before it knows the
	// old password was even asked for.
	switch {
	case len(auth) > 0:
		if err := s.authorizePasswordStage(userID, auth, " to change the password"); err != nil {
			return err
		}
	case oldPassword != "":
		// old_password is the deprecated spelling of the same proof and clients still send
		// it. A wrong one is answered the way the exchange answers a wrong credential: the
		// challenge again, so a client that reads the 401 can ask the person again.
		if err := s.verifyPassword(user, oldPassword); err != nil {
			var merr *matrix.Error
			if errors.As(err, &merr) && merr.HTTPStatus() == http.StatusForbidden {
				return s.passwordChallenge("the old password is incorrect")
			}
			return err
		}
	default:
		return s.passwordChallenge("additional authentication is required to change the password")
	}
	if newPassword == "" {
		return matrix.NewError(matrix.ErrCodeWeakPassword, 400, "password is too short")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return matrix.ErrInternal(err)
	}
	user.PasswordHash = string(hash)
	// A reset password is hashed here, so it is no longer a Synapse hash: leaving the scheme
	// set would have the login path apply a pepper to a hash that never had one, and the
	// account could not sign in with the password it had just chosen.
	user.PasswordScheme = ""
	if err := s.db.UserRepo.Save(user); err != nil {
		return matrix.ErrInternal(err)
	}
	if logoutDevices != nil && !*logoutDevices {
		return nil
	}
	if err := s.db.SessionRepo.DeleteExceptDevice(userID, deviceID); err != nil {
		return matrix.ErrInternal(err)
	}
	// A pusher belongs to the session that registered it. A password change ends the
	// other sessions, so the pushers that were made with them end too; the one that
	// made the change survives, because the device that is holding this very request
	// is still signed in.
	// Counted before the delete, because a pusher that disappears without a trace is how an
	// operator spends an evening: "no notifications" and nothing in the log to look at.
	lost := 0
	if known, err := s.db.PusherRepo.List(userID); err == nil {
		for _, pusher := range known {
			if pusher.DeviceID != deviceID {
				lost++
			}
		}
	}
	if err := s.db.PusherRepo.DeleteExceptDevice(userID, deviceID); err != nil {
		return matrix.ErrInternal(err)
	}
	if lost > 0 {
		log.Printf("push: forgot %d pusher(s) of %s because their sessions were signed out; the app "+
			"has to register again for notifications to come back", lost, userID)
	}
	return nil
}

// DeactivateAccount disables an account and revokes all of its sessions.
func (s *Service) DeactivateAccount(ctx context.Context, userID string, auth matrix.Object) (matrix.Object, error) {
	if err := s.checkAuthFlow(ctx, auth, matrix.LocalpartOf(userID)); err != nil {
		return nil, err
	}
	if err := s.DeactivateLocalAccount(ctx, userID); err != nil {
		return nil, err
	}
	// One field answers this endpoint. `no-support` is for an identifier that could not be
	// unbound, and the schema says the answer "must be `success` if the homeserver has no
	// identifiers to unbind for the user" - Lattice stores no identifiers bound to an
	// identity server at all, so there is never one to fail. The identity-server fields a
	// Synapse answer carries alongside are its own history, not the specification's.
	return matrix.Object{"id_server_unbind_result": "success"}, nil
}

// DeactivateLocalAccount is deactivation on its own, without the User-Interactive Auth
// the endpoint asks for first: the account stops authenticating, its sessions, keys and
// backups go with it, and it forgets every room it was in. It establishes nothing about
// the caller, because it is for someone who has already established that they may act -
// the owner through the flow above, or the operator at a keyboard over a file they own.
//
// The account row stays, marked deactivated with its password cleared, rather than
// being deleted. A Matrix user ID is written into every event that account ever sent,
// so the name has to stay taken: delete the row and a later account can be created
// under the same ID, in rooms that still show the old account's messages as belonging
// to it.
func (s *Service) DeactivateLocalAccount(ctx context.Context, userID string) error {
	if !s.LocalUser(userID) {
		return matrix.ErrNotFound("no such user %s", userID)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.db.UserRepo.Deactivate(userID); err != nil {
		return matrix.ErrInternal(err)
	}
	if err := s.db.SessionRepo.DeleteByUser(userID); err != nil {
		return matrix.ErrInternal(err)
	}
	// The key material of a deactivated account goes with it: nobody should be
	// able to start an end-to-end session with an account that no longer exists.
	// That includes the cross-signing keys, which would otherwise keep vouching
	// for a user who is gone, and the backed up room keys.
	if err := s.DropDeviceKeys(ctx, userID); err != nil {
		return err
	}
	if err := s.DropCrossSigning(ctx, userID); err != nil {
		return err
	}
	if err := s.DropKeyBackups(ctx, userID); err != nil {
		return err
	}
	rooms, err := s.db.MembershipRepo.RoomsFor(userID)
	if err != nil {
		return matrix.ErrInternal(err)
	}
	for _, roomID := range rooms {
		if err := s.db.MembershipRepo.Forget(roomID, userID); err != nil {
			return matrix.ErrInternal(err)
		}
	}
	return nil
}

// SetAccountFlag locks or suspends an account. flag is "lock" or "suspend".
func (s *Service) SetAccountFlag(ctx context.Context, targetUserID, flag string, enabled, skipAuth bool, auth matrix.Object) (bool, error) {
	if !s.LocalUser(targetUserID) {
		return false, matrix.ErrNotFound("no such user %s", targetUserID)
	}
	if !skipAuth {
		if err := s.checkAuthFlow(ctx, auth, matrix.LocalpartOf(targetUserID)); err != nil {
			return false, err
		}
	}
	user, err := s.db.UserRepo.GetByID(targetUserID)
	if err != nil {
		if persist.IsNotFound(err) {
			return false, matrix.ErrNotFound("no such user %s", targetUserID)
		}
		return false, matrix.ErrInternal(err)
	}
	switch flag {
	case "lock":
		user.Locked = enabled
	case "suspend":
		user.Suspended = enabled
		if enabled {
			if err := s.db.SessionRepo.DeleteByUser(targetUserID); err != nil {
				return false, matrix.ErrInternal(err)
			}
		}
	default:
		return false, matrix.ErrInvalidParam("unknown account flag %q", flag)
	}
	if err := s.db.UserRepo.Save(user); err != nil {
		return false, matrix.ErrInternal(err)
	}
	return enabled, nil
}

// AccountFlags reports the administrative flags of an account.
func (s *Service) AccountFlags(ctx context.Context, targetUserID, flag string) (bool, error) {
	user, err := s.db.UserRepo.GetByID(targetUserID)
	if err != nil {
		if persist.IsNotFound(err) {
			return false, matrix.ErrNotFound("no such user %s", targetUserID)
		}
		return false, matrix.ErrInternal(err)
	}
	switch flag {
	case "lock":
		return user.Locked, nil
	case "suspend":
		return user.Suspended, nil
	default:
		return false, matrix.ErrInvalidParam("unknown account flag %q", flag)
	}
}

// OpenIDToken mints a token that a third party can exchange for the user's
// identity through federation.
func (s *Service) OpenIDToken(ctx context.Context, userID string) (matrix.Object, error) {
	token := matrix.NewToken()
	expiresAt := s.Now().Add(24 * time.Hour)
	key := "openid." + token
	if err := s.db.MetaRepo.Set(key, userID+"|"+FormatPos(uint64(expiresAt.Unix()))); err != nil {
		return nil, matrix.ErrInternal(err)
	}
	return matrix.Object{
		"access_token":       token,
		"expires_in":         int64(24 * time.Hour / time.Second),
		"matrix_server_name": s.serverName,
		"token_type":         "Bearer",
	}, nil
}

// OpenIDUser resolves an OpenID token into a user ID.
func (s *Service) OpenIDUser(ctx context.Context, token string) (string, error) {
	value, err := s.db.MetaRepo.Get("openid." + token)
	if err != nil {
		if persist.IsNotFound(err) {
			return "", matrix.ErrNotFound("unknown OpenID token")
		}
		return "", matrix.ErrInternal(err)
	}
	userID, expiry, found := strings.Cut(value, "|")
	if !found {
		return "", matrix.ErrNotFound("unknown OpenID token")
	}
	if expirySeconds, err := strconv.ParseInt(expiry, 10, 64); err != nil ||
		expirySeconds < s.Now().Unix() {
		return "", matrix.ErrNotFound("OpenID token has expired")
	}
	return userID, nil
}

// WhoIs returns the sessions and devices of a user, for administrators.
func (s *Service) WhoIs(ctx context.Context, targetUserID string) (matrix.Object, error) {
	if !s.LocalUser(targetUserID) {
		return nil, matrix.ErrNotFound("user %s not found", targetUserID)
	}
	devices, err := s.db.DeviceRepo.List(targetUserID)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	sessions := matrix.Object{}
	for _, device := range devices {
		sessions[device.DeviceID] = matrix.Object{
			"device_id":      device.DeviceID,
			"display_name":   device.DisplayName,
			"last_seen_ts":   device.LastActiveTS,
			"last_seen_ip":   device.LastActiveIP,
			"conn_last_seen": device.LastActiveTS,
		}
	}
	return matrix.Object{"devices": sessions}, nil
}
