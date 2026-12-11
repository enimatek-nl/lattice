package service

import (
	"context"
	"net"
	"strings"

	"github.com/enimatek-nl/lattice/internal/urlpreview"
)

// previewSink stores a preview's picture as this server's own content.
//
// It is a thin adapter, and the point of it is the user id: content fetched because a particular
// person asked for a preview is recorded as theirs, the same way their uploads are. That keeps one
// rule true across the content store - every piece of content has an owner - which matters later for
// the questions an operator asks about what a server holds and for whom.
type previewSink struct {
	svc *Service
}

// StoreLocal implements urlpreview.Sink.
func (s previewSink) StoreLocal(ctx context.Context, userID, contentType string, body []byte) (string, error) {
	mediaID, err := s.svc.UploadMedia(ctx, userID, "", contentType, body)
	if err != nil {
		return "", err
	}
	return "mxc://" + s.svc.ServerName() + "/" + mediaID, nil
}

// NewPreviewer builds the URL previewer for this homeserver. The options come from the operator's
// flags; a previewer built with Enabled false answers every question with ErrDisabled and never goes
// out, which is the default.
func (s *Service) NewPreviewer(opts urlpreview.Options, logf func(format string, args ...any)) *urlpreview.Previewer {
	if !opts.Enabled {
		return urlpreview.New(opts, nil, logf)
	}
	// A preview image has to fit this server's own upload limit as well: it is stored through the
	// same door as a user's upload, and content that could not be uploaded by the person whose
	// preview it is should not be stored because of it.
	if opts.MaxImageBytes > s.maxUploadSize && s.maxUploadSize > 0 {
		opts.MaxImageBytes = s.maxUploadSize
	}
	return urlpreview.New(opts, previewSink{svc: s}, logf)
}

// ParsePreviewNetworks turns the operator's list of CIDRs into networks, refusing a typo rather
// than quietly ignoring the network they meant to allow.
func ParsePreviewNetworks(values []string) ([]*net.IPNet, error) {
	var networks []*net.IPNet
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		_, network, err := net.ParseCIDR(value)
		if err != nil {
			// A bare address is what an operator reaches for when they mean one host, and
			// guessing it here would mean a mistyped rule silently allows a whole range.
			if ip := net.ParseIP(value); ip != nil {
				mask := net.CIDRMask(32, 32)
				if ip.To4() == nil {
					mask = net.CIDRMask(128, 128)
				}
				networks = append(networks, &net.IPNet{IP: ip, Mask: mask})
				continue
			}
			return nil, err
		}
		networks = append(networks, network)
	}
	return networks, nil
}
