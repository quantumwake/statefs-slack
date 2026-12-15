package core

import (
	"context"
	"fmt"
)

// Registrar gives the bridge its statefs key, once (SPEC §5). It makes a
// keypair, enrolls the public key with the capabilities read and write,
// and stores the identity file. It never asks for own or manage.
type Registrar struct {
	enroller Enroller
	keys     KeyStore
	keygen   func() (identity, publicKey []byte, err error)
}

// NewRegistrar builds a Registrar. keygen makes a new identity file and
// answers its public key.
func NewRegistrar(e Enroller, ks KeyStore, keygen func() (identity, publicKey []byte, err error)) *Registrar {
	return &Registrar{enroller: e, keys: ks, keygen: keygen}
}

// Register enrolls a new key with the single-use enrollURL and stores it.
// When the KeyStore already has an identity, it does nothing and answers
// created false. It answers the name of the identity that holds the key.
//
// It enrolls before it stores. If the store fails after the enrollment,
// the URL is spent: mint a new one and run again.
func (r *Registrar) Register(ctx context.Context, enrollURL string) (username string, created bool, err error) {
	_, ok, err := r.keys.Load(ctx)
	if err != nil {
		return "", false, fmt.Errorf("load identity: %w", err)
	}
	if ok {
		return "", false, nil
	}
	identity, publicKey, err := r.keygen()
	if err != nil {
		return "", false, fmt.Errorf("make key: %w", err)
	}
	username, err = r.enroller.Enroll(ctx, enrollURL, publicKey, []string{"read", "write"})
	if err != nil {
		return "", false, fmt.Errorf("enroll: %w", err)
	}
	if err := r.keys.Save(ctx, identity); err != nil {
		return "", false, fmt.Errorf("save identity: %w", err)
	}
	return username, true, nil
}
