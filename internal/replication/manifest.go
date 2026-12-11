package replication

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
)

var manifestMagic = [8]byte{'M', 'A', 'W', 'B', 'L', 'K', '0', '1'}

type manifestHeader struct {
	Magic [8]byte
	Size  int64
	Base  [sha256.Size]byte
	Disk  ManifestDisk
}

type ManifestDisk struct {
	GUID       [16]byte
	SectorSize uint32
}

// WriteBlockManifest writes one SHA-256 per replication block, in disk order.
// The caller must discard output if the base does not match the expected hash.
func WriteBlockManifest(ctx context.Context, dst io.Writer, base Image, expected [sha256.Size]byte, disk ManifestDisk) ([sha256.Size]byte, error) {
	var empty [sha256.Size]byte
	if base.Size() <= 0 {
		return empty, errors.New("empty manifest base image")
	}
	manifestHash, baseHash := sha256.New(), sha256.New()
	out := bufio.NewWriter(io.MultiWriter(dst, manifestHash))
	if err := binary.Write(out, binary.LittleEndian, manifestHeader{manifestMagic, base.Size(), expected, disk}); err != nil {
		return empty, err
	}
	err := scan(ctx, base, func(_ int64, block []byte) error {
		baseHash.Write(block)
		digest := sha256.Sum256(block)
		_, err := out.Write(digest[:])
		return err
	})
	if err != nil {
		return empty, err
	}
	if [sha256.Size]byte(baseHash.Sum(nil)) != expected {
		return empty, errors.New("manifest base SHA-256 does not match the verified generation")
	}
	if err := out.Flush(); err != nil {
		return empty, err
	}
	return [sha256.Size]byte(manifestHash.Sum(nil)), nil
}

// DeltaFromManifest scans the source and authenticates the manifest against
// its trusted hash before the caller can publish the delta.
func DeltaFromManifest(ctx context.Context, dst io.WriteSeeker, current Image, manifest io.Reader, baseSHA256, manifestSHA256 [sha256.Size]byte, disk ManifestDisk) (VerifiedDelta, error) {
	digest := sha256.New()
	reader := bufio.NewReader(io.TeeReader(manifest, digest))
	var header manifestHeader
	if err := binary.Read(reader, binary.LittleEndian, &header); err != nil {
		return VerifiedDelta{}, err
	}
	if header.Magic != manifestMagic || header.Size <= 0 || header.Size != current.Size() || header.Base != baseSHA256 || header.Disk != disk {
		return VerifiedDelta{}, errors.New("block manifest does not match the verified generation or source disk")
	}
	return writeDelta(ctx, dst, current, func(_ int64, block []byte) (bool, error) {
		var original [sha256.Size]byte
		if _, err := io.ReadFull(reader, original[:]); err != nil {
			return false, err
		}
		return sha256.Sum256(block) != original, nil
	}, func() ([sha256.Size]byte, error) {
		if _, err := reader.ReadByte(); err != io.EOF {
			if err != nil {
				return header.Base, err
			}
			return header.Base, errors.New("block manifest contains trailing data")
		}
		if [sha256.Size]byte(digest.Sum(nil)) != manifestSHA256 {
			return header.Base, errors.New("block manifest SHA-256 does not match the verified manifest")
		}
		return header.Base, nil
	}, 0)
}
