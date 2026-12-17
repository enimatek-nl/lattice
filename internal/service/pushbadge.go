package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// The second half of what a pusher is owed: a phone that woke up for a message
// should stop showing it once the person has read that message somewhere else.
//
// This is the behaviour every household member learned to expect from the old
// server - read on the laptop, the banner leaves the phone's drawer without the
// app ever being opened - and it is not a client trick. The client that read
// tells the homeserver (a receipt, a read marker), and the homeserver knocks at
// the push gateway again with a body that is not about any event: it carries
// only the new unread count, and an app that sees that count drop clears what
// it posted. Synapse does exactly this in HttpPusher._update_badge, reached
// from PusherPool.on_new_receipts, and calls it "largely redundant" in a
// comment. The phones disagree: without this knock the banner stays until the
// app is opened and reconciles the room itself.

// refreshPushBadge tells every push gateway of a user how many notifications
// are left after the user marked something read. It is called from the two
// places a local person says "I have read this" - the receipt endpoint and the
// read marker - and never from a receipt relayed by a peer server: a person's
// own readers clear their own phones, and Synapse agrees (its receipt hook
// fires for the acting user's pushers only).
//
// Nothing here blocks: the recomputed badge travels through the same queue as
// the notifications, so a gateway that hangs costs a request the same way a
// notification push does, and a server with no pushers asks nothing of anyone.
func (s *Service) refreshPushBadge(ctx context.Context, userID string) {
	// The pushers decide first: counting the rooms of a user who has no device
	// to tell is work for nobody, and it is the common case for an account on
	// a desktop only.
	pushers, err := s.db.PusherRepo.List(userID)
	if err != nil {
		log.Printf("push: cannot list the pushers of %s for the badge: %v", userID, err)
		return
	}
	if len(pushers) == 0 {
		return
	}
	total, err := s.unreadBadge(ctx, userID)
	if err != nil {
		log.Printf("push: cannot count the unread of %s for the badge: %v", userID, err)
		return
	}

	// The grouping is the one the notifications use - one request per gateway
	// and format - so the badge never races a notification over which devices
	// share a knock.
	groups := map[string]*pushGroup{}
	var order []string
	for _, pusher := range pushers {
		if pusher.Kind != "http" || !pusher.Active {
			continue
		}
		data := matrix.MustParseObject([]byte(pusher.Data))
		url, _ := data["url"].(string)
		if url == "" {
			continue
		}
		format, _ := data["format"].(string)
		key := url + "\x00" + format
		group := groups[key]
		if group == nil {
			group = &pushGroup{url: url, format: format}
			groups[key] = group
			order = append(order, key)
		}
		group.owners = append(group.owners, pushOwner{UserID: pusher.UserID, AppID: pusher.AppID, PushKey: pusher.PushKey})
		group.devices = append(group.devices, pushDevice{
			AppID:     pusher.AppID,
			PushKey:   pusher.PushKey,
			PushKeyTS: pushkeyTS(pusher, s.now()),
			Data:      pusherDeviceData(data),
			// No tweaks: a badge is not allowed to make a sound, and Synapse
			// sends this body without them for the same reason.
		})
	}

	for _, key := range order {
		group := groups[key]
		// A receipt arrives for every scrolled-past message, and Synapse does
		// not knock per scroll either: a gateway that already carries this
		// number needs no second copy of it. The remembering is dropped the
		// moment a real notification queues for the same group, because that
		// push just changed the number the phone is showing without telling
		// this bookkeeping - see [Service.forgetBadge].
		if !s.changeBadge(userID+"\x00"+key, total) {
			continue
		}
		body, err := json.Marshal(map[string]any{
			"notification": map[string]any{
				// The empty id, the null type and the empty sender are what
				// Synapse sends, and an app tells this body from a
				// notification by exactly that: it is the drawer being
				// corrected, not a message arriving.
				"id":     "",
				"type":   nil,
				"sender": "",
				// The count keeps its zero here, where a notification would
				// have omitted it: the zero is the whole message.
				"counts":  map[string]any{"unread": total},
				"devices": group.devices,
			},
		})
		if err != nil {
			log.Printf("push: cannot render the badge for %s: %v", userID, err)
			continue
		}
		s.queuePush(pushTask{
			url:     group.url,
			what:    fmt.Sprintf("the badge update of %s", userID),
			body:    body,
			devices: group.owners,
		})
	}
}

// unreadBadge is the number a gateway puts on the app icon: every notification
// of the user that no read position has reached yet, summed over the rooms
// they stand in. It shares its definition of "unacknowledged" with the counts
// of a notification push - [Service.unacknowledgedCounts - because a badge
// that disagrees with the banner under it is a bug report away.
func (s *Service) unreadBadge(ctx context.Context, userID string) (int64, error) {
	roomIDs, err := s.RoomIDsForUser(ctx, userID, "join")
	if err != nil {
		return 0, err
	}
	var total int64
	for _, roomID := range roomIDs {
		count, _, err := s.unacknowledgedCounts(ctx, userID, roomID)
		if err != nil {
			return 0, err
		}
		total += count
	}
	return total, nil
}

// changeBadge reports whether this group's remembered badge moved to the given
// number. A group never remembered is a group that has to be told: after a
// restart the phone may still be showing what the server no longer counts.
func (s *Service) changeBadge(key string, total int64) bool {
	s.push.mu.Lock()
	defer s.push.mu.Unlock()
	if s.push.badges == nil {
		s.push.badges = map[string]int64{}
	}
	last, seen := s.push.badges[key]
	if seen && last == total {
		return false
	}
	s.push.badges[key] = total
	return true
}

// forgetBadge drops a group's remembered badge, because a notification just
// queued for it: the phone now shows one more than any number this bookkeeping
// vouched for, so the next badge - even one that looks identical - has to go
// out again. Without this, "read everything, a new message arrives, read it on
// the web" would compute the same zero the drawer already saw and skip the
// only knock that could clear the new banner.
func (s *Service) forgetBadge(key string) {
	s.push.mu.Lock()
	defer s.push.mu.Unlock()
	delete(s.push.badges, key)
}
