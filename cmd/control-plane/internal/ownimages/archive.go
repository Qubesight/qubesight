// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package ownimages

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/qubesight/control-plane/internal/imageid"
)

// What an image archive has to be to count as the signed image of a record, shared by the update service (the single-server MinIO step), the control plane (the cluster
// jobs and the channel download) and the publisher's tool. The archive is judged by what it says about itself: the configuration digest of its image and the layer list, both of
// which are compared with the record's entry. (`docker load` checks the layers against those digests; the loaded image is checked once more by the step that loads it.)

// ArchiveFileName is the file name an image's archive has on the channel and in <install dir>/infra-images/: the reference with "/", ":" and "@" replaced by "_" and ".tar.gz"
// (make-infra-images.sh names the plain archive the same way with ".tar").
func ArchiveFileName(ref string) string {
	return strings.NewReplacer("/", "_", ":", "_", "@", "_").Replace(ref) + ".tar.gz"
}

// ArchiveKind says what is wrong with an archive.
type ArchiveKind int

const (
	ArchiveUnreadable  ArchiveKind = iota // not an image archive, or the image of the record is not in it
	ArchiveWrongID                        // its configuration digest is not the recorded one
	ArchiveWrongLayers                    // the digest matches but the layer list does not (or the archive carries none)
)

// ArchiveError is a refusal of an archive; Text gives it in both languages.
type ArchiveError struct {
	Kind      ArchiveKind
	Ref       string
	Want, Got string
	Cause     error
}

func (e *ArchiveError) Error() string {
	switch e.Kind {
	case ArchiveWrongID:
		return fmt.Sprintf("the archive holds %.19s, the signed record lists %.19s for %s", e.Got, e.Want, e.Ref)
	case ArchiveWrongLayers:
		return fmt.Sprintf("the layers of the archive's %s do not match the signed record", e.Ref)
	}
	if e.Cause != nil {
		return "the archive could not be read: " + e.Cause.Error()
	}
	return "the archive could not be read"
}

func (e *ArchiveError) Unwrap() error { return e.Cause }

// Text is the refusal in Turkish and English.
func (e *ArchiveError) Text() (tr, en string) {
	switch e.Kind {
	case ArchiveWrongID:
		return fmt.Sprintf("arşivdeki imaj (%.19s) sürümün imzalı kaydındaki imaj (%.19s) değil", e.Got, e.Want),
			fmt.Sprintf("the image in the archive (%.19s) is not the image in the signed record of this release (%.19s)", e.Got, e.Want)
	case ArchiveWrongLayers:
		return "arşivdeki imajın katmanları sürümün imzalı kaydındakilerle uyuşmuyor",
			"the layers of the image in the archive do not match the signed record of this release"
	}
	return "arşiv bir imaj arşivi olarak okunamadı ya da kayıttaki imajı içermiyor", "the archive could not be read as an image archive, or it does not hold the recorded image"
}

// VerifyArchive reads the archive file and checks that it holds the image ref of the record entry im: the same configuration digest AND the same layers.
func VerifyArchive(file, ref string, im Image) error {
	facts, err := imageid.ReadFile(file)
	if err != nil {
		return &ArchiveError{Kind: ArchiveUnreadable, Ref: ref, Cause: err}
	}
	got, err := facts.Image(ref)
	if err != nil {
		return &ArchiveError{Kind: ArchiveUnreadable, Ref: ref, Cause: err}
	}
	if imageid.NormID(got.ConfigID) != imageid.NormID(im.ID) {
		return &ArchiveError{Kind: ArchiveWrongID, Ref: ref, Want: im.ID, Got: got.ConfigID}
	}
	if len(got.Layers) == 0 || imageid.JoinLayers(got.Layers) != imageid.NormLayers(im.LayerString()) {
		return &ArchiveError{Kind: ArchiveWrongLayers, Ref: ref, Want: im.ID, Got: got.ConfigID}
	}
	return nil
}

// FileSHA256 is the hex SHA-256 of a file.
func FileSHA256(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ErrNoRecord: no signed record in force lists the image.
var ErrNoRecord = errors.New("no signed record lists this image")
