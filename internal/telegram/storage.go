package telegram

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"go.etcd.io/bbolt"
)

var (
	sessionBucketName = []byte("session")
	sessionKeyName    = []byte("session")
)

type Storage struct {
	db *bbolt.DB
}

func NewStorage(path string) (*Storage, error) {
	opts := &bbolt.Options{ //nolint:exhaustruct_v5
		NoFreelistSync: true,
		ReadOnly:       false,
		Timeout:        1 * time.Second,
		NoGrowSync:     false,
		FreelistType:   bbolt.FreelistArrayType,
	}
	db, err := bbolt.Open(path, 0o600, opts)
	if nil != err {
		return nil, fmt.Errorf("open database: %w", err)
	}

	if err := createBuckets(db); nil != err {
		return nil, errors.Join(fmt.Errorf("create buckets: %w", err), db.Close())
	}

	return &Storage{db: db}, nil
}

func createBuckets(db *bbolt.DB) error {
	err := db.Update(func(tx *bbolt.Tx) error {
		if _, err := tx.CreateBucketIfNotExists(sessionBucketName); nil != err {
			return fmt.Errorf("create session bucket: %w", err)
		}

		if _, err := tx.CreateBucketIfNotExists(uploadedAudioBucketName); nil != err {
			return fmt.Errorf("create uploaded audio bucket: %w", err)
		}

		if _, err := tx.CreateBucketIfNotExists(uploadedPhotoBucketName); err != nil {
			return fmt.Errorf("create uploaded photo bucket: %w", err)
		}

		return nil
	})
	if nil != err {
		return fmt.Errorf("create buckets: %w", err)
	}

	return nil
}

func (s *Storage) Close() error {
	if err := s.db.Close(); nil != err {
		return fmt.Errorf("close database: %w", err)
	}

	return nil
}

func (s *Storage) LoadSession(_ context.Context) ([]byte, error) {
	var session []byte // A missing session is returned as nil.
	err := s.db.View(func(tx *bbolt.Tx) error {
		session = bytes.Clone(tx.Bucket(sessionBucketName).Get(sessionKeyName))
		return nil
	})
	if nil != err {
		return nil, fmt.Errorf("load session: %w", err)
	}

	return session, nil
}

func (s *Storage) StoreSession(_ context.Context, session []byte) error {
	err := s.db.Update(func(tx *bbolt.Tx) error {
		if err := tx.Bucket(sessionBucketName).Put(sessionKeyName, session); nil != err {
			return fmt.Errorf("store session: %w", err)
		}

		return nil
	})
	if nil != err {
		return fmt.Errorf("store session: %w", err)
	}

	return nil
}

func (s *Storage) DeleteSession(_ context.Context) error {
	err := s.db.Update(func(tx *bbolt.Tx) error {
		if err := tx.Bucket(sessionBucketName).Delete(sessionKeyName); nil != err {
			return fmt.Errorf("delete session: %w", err)
		}

		return nil
	})
	if nil != err {
		return fmt.Errorf("delete session: %w", err)
	}

	return nil
}
