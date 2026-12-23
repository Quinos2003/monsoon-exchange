package ports

import (
	"context"
	"errors"
)

var (
	// ErrPlayerExists means the name is already registered.
	ErrPlayerExists = errors.New("player name taken")
	// ErrPlayerLimit means registration is closed: the cap is reached.
	ErrPlayerLimit = errors.New("player limit reached")
)

// PlayerStore keeps registered player names and the hash of each player's
// secret.
type PlayerStore interface {
	// Register stores name with secretHash if the name is free and fewer
	// than max players exist, atomically. It returns ErrPlayerExists or
	// ErrPlayerLimit otherwise.
	Register(ctx context.Context, name string, secretHash []byte, max int) error
	// SecretHash returns the stored hash for name.
	SecretHash(ctx context.Context, name string) (hash []byte, found bool, err error)
	// Delete removes name. Used to undo a registration whose setup failed.
	Delete(ctx context.Context, name string) error
}
