package telegram

import (
	"fmt"

	"go.etcd.io/bbolt"
)

var uploadedPhotoBucketName = []byte("uploaded_photo")

func (s *Storage) uploadedPhoto(key string) (string, error) {
	var value string
	err := s.db.View(func(tx *bbolt.Tx) error {
		value = string(tx.Bucket(uploadedPhotoBucketName).Get([]byte(key)))
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("read uploaded photo: %w", err)
	}

	return value, nil
}

func (s *Storage) storeUploadedPhoto(key, value string) error {
	err := s.db.Update(func(tx *bbolt.Tx) error {
		return tx.Bucket(uploadedPhotoBucketName).Put([]byte(key), []byte(value))
	})
	if err != nil {
		return fmt.Errorf("update uploaded photo: %w", err)
	}

	return nil
}

func (s *Storage) invalidateUploadedPhoto(key, stale string) error {
	err := s.db.Update(func(tx *bbolt.Tx) error {
		bucket := tx.Bucket(uploadedPhotoBucketName)
		if string(bucket.Get([]byte(key))) != stale {
			return nil
		}

		return bucket.Delete([]byte(key))
	})
	if err != nil {
		return fmt.Errorf("invalidate uploaded photo: %w", err)
	}

	return nil
}
