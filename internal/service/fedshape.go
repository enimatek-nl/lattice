package service

// The three `make_*` endpoints ask one question in three corners of the protocol: which
// events must a membership the asking server is about to sign build on. What they get back
// is a shape and not an authorisation - the room decides that when the signed event
// arrives - so everything here is arithmetic over the room's own graph, with the room's
// exclusion list applied to the asking server before any of it is read.
//
// [Service.roomForShape] is the door, [Service.membershipShapeHere] is the arithmetic, and
// [Service.membershipTemplate] is the answer they are asked for.

import (
	"context"

	"gorm.io/gorm"

	"github.com/enimatek-nl/lattice/internal/federation"
	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// roomForShape loads the room a peer is asking this server to shape a membership for, and
// applies the room's exclusion list to the asking server.
//
// It is not [Service.roomForPeer]. The endpoints that answer with a shape refuse a server
// the room excluded, and they do not require the peer to hold a membership in the room:
// a stranger is allowed to ask what a join into it would have to cite, and answering is
// what lets it build an event the room can judge. The context is checked first because a
// request whose caller has gone should not read a graph it will never answer from.
func (s *Service) roomForShape(ctx context.Context, roomID, peer string) (*persist.Room, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	room, err := s.db.RoomRepo.Get(roomID)
	if err != nil {
		if persist.IsNotFound(err) {
			return nil, matrix.ErrNotFound("this server holds no room %s", roomID)
		}
		return nil, matrix.ErrInternal(err)
	}
	acl, err := s.roomServerACL(ctx, roomID)
	if err != nil {
		return nil, err
	}
	if !federation.ServerAllowed(acl, peer) {
		return nil, matrix.ErrForbidden("this room excludes %s", peer)
	}
	return room, nil
}

// membershipShapeHere is the template this server would hand a peer for a room it holds:
// where a new membership event attaches to the graph, which state authorises it, and -
// when the caller asks for it - the membership the new event replaces. The server answering
// make_join and a server that is in a room but does not host it and finishes the join
// itself need the same shape, and two copies of that arithmetic drifting apart is a
// membership one server signs and every other one refuses.
//
// `membership` is what the draft being shaped says, because the membership decides which
// state the auth selection names: a join has to cite the room's join rule, and a draft
// without content reads as a membership change of no kind, which quietly answers make_join
// with an auth set the joining server's own rules then refuse. `authorised` is the witness a
// restricted join names, empty for every other membership. `reportPrevious` asks for the
// membership being ended; a knock leaves it out, because a knock ends nothing it could
// explain.
func (s *Service) membershipShapeHere(ctx context.Context, roomID, userID, version, membership,
	authorised string, reportPrevious bool) ([]string, []string, int64, matrix.Object, error) {
	var (
		prevIDs  []string
		authIDs  []string
		depth    int64
		unsigned matrix.Object
	)
	if err := s.db.Tx(func(tx *gorm.DB) error {
		events := persist.NewEventRepo(tx)
		leaves, err := events.ForwardExtremities(roomID, maxPrevEvents)
		if err != nil {
			return matrix.ErrInternal(err)
		}
		prevIDs = leaves
		depth, err = depthAfter(events, roomID, prevIDs)
		if err != nil {
			return err
		}
		// The membership the room holds for this user is what the new event replaces, and the
		// replacement is only legible next to what came before it: a client shown a join cannot
		// tell an accepted invitation from a knock that was let in. The room's server is the one
		// that knows, so it puts that in the shape it hands over - in "unsigned", which is not
		// signed and is not part of what the joining server hashes.
		key := userID
		if reportPrevious {
			if previous, err := persist.NewStateRepo(tx).Get(roomID, matrix.TypeMember, key); err == nil {
				unsigned = matrix.Object{}
				var before matrix.Object
				if err := matrix.DecodeContent(matrix.RawMessage(previous.Content), &before); err == nil && len(before) > 0 {
					unsigned["prev_content"] = before
				}
				if previous.Sender != "" {
					unsigned["prev_sender"] = previous.Sender
				}
				if len(unsigned) == 0 {
					unsigned = nil
				}
			} else if !persist.IsNotFound(err) {
				return matrix.ErrInternal(err)
			}
		}
		// The witness belongs in the auth events. A join that names the user who vouched for it
		// cites that user's membership as part of what authorises it, and a chain built as though
		// the claim were not there is a chain the room's own rules refuse the next time they are
		// read - which is not at make_join, but later, when the join is cited as authority for
		// something else.
		draft := matrix.Object{"membership": membership}
		if authorised != "" {
			draft["join_authorised_via_users_server"] = authorised
		}
		authIDs, err = selectAuthEvents(persist.NewStateRepo(tx), &EventDraft{
			RoomID:   roomID,
			Type:     matrix.TypeMember,
			StateKey: &key,
			Sender:   userID,
			Content:  matrix.Encode(draft),
		}, version)
		return err
	}); err != nil {
		return nil, nil, 0, nil, err
	}
	return prevIDs, authIDs, depth, unsigned, nil
}

// membershipTemplate is the answer a make_* endpoint wraps in `{"room_version": ...,
// "event": ...}`: a membership event of the room's graph, unsigned by nobody yet.
//
// The membership is part of the shape. A template without content is not a membership
// waiting to be signed but a shape a peer cannot finish: gomatrixserverlib marshals the
// content member of its proto event and fails on an empty one, so an answer that leaves it
// out cannot be signed at all.
func (s *Service) membershipTemplate(roomID, userID, membership string, prevIDs, authIDs []string,
	depth int64, unsigned matrix.Object, authorised string) matrix.Object {
	template := matrix.Object{
		"room_id":          roomID,
		"type":             matrix.TypeMember,
		"sender":           userID,
		"state_key":        userID,
		"origin_server_ts": s.NowMS(),
		"depth":            depth,
		"prev_events":      pduIDList(prevIDs),
		"auth_events":      pduIDList(authIDs),
		"content": func() matrix.Object {
			content := matrix.Object{"membership": membership}
			if authorised != "" {
				content["join_authorised_via_users_server"] = authorised
			}
			return content
		}(),
	}
	if unsigned != nil {
		template["unsigned"] = unsigned
	}
	return template
}
