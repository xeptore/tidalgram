package fs

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type AuthFile string

func AuthFileFrom(dir, filename string) AuthFile {
	return AuthFile(filepath.Join(dir, filename))
}

type AuthFileContent struct {
	Token        string `json:"token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresAt    int64  `json:"expires_at"`
	CountryCode  string `json:"country_code"`
}

func (f AuthFile) Read() (c *AuthFileContent, err error) {
	file, err := os.OpenFile(f.path(), os.O_RDONLY, 0o0600)
	if nil != err {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}

		return nil, fmt.Errorf("open token file: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close token file: %w", closeErr))
		}
	}()

	if err := json.UnmarshalRead(file, &c, json.RejectUnknownMembers(true)); nil != err {
		return nil, fmt.Errorf("decode token file contents: %w", err)
	}

	return c, nil
}

func (f AuthFile) Write(c AuthFileContent) (err error) {
	file, err := os.CreateTemp(filepath.Dir(f.path()), ".tidal-auth-*")
	if nil != err {
		return fmt.Errorf("create temporary token file: %w", err)
	}
	defer func() {
		if removeErr := os.Remove(file.Name()); nil != removeErr && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("remove temporary token file: %w", removeErr))
		}
	}()

	writeErr := json.MarshalEncode(jsontext.NewEncoder(file), c)
	if writeErr != nil {
		writeErr = fmt.Errorf("encode temporary token file: %w", writeErr)
	} else if syncErr := file.Sync(); syncErr != nil {
		writeErr = fmt.Errorf("sync temporary token file: %w", syncErr)
	}
	if closeErr := file.Close(); closeErr != nil {
		return errors.Join(writeErr, fmt.Errorf("close temporary token file: %w", closeErr))
	}
	if writeErr != nil {
		return writeErr
	}

	if err := os.Rename(file.Name(), f.path()); nil != err {
		return fmt.Errorf("replace token file: %w", err)
	}

	return nil
}

func (f AuthFile) path() string {
	return string(f)
}
