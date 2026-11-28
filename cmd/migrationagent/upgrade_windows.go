package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func upgradeService(ctx context.Context, directory string) error {
	target := filepath.Join(directory, "migrationagent.exe")
	state := filepath.Join(directory, "State")
	if _, err := readServiceConfiguration(filepath.Join(state, "enrollment.json")); err != nil {
		return errors.New("L’enrôlement existant est illisible.")
	}
	staging, err := os.MkdirTemp(directory, ".agent-upgrade-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	replacement := filepath.Join(staging, "replacement.exe")
	if err := stageUpgradeBinary(replacement); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// Once service removal begins, finish the operation even if the caller cancels.
	ctx = context.WithoutCancel(ctx)
	if err := removeServiceAt(ctx, target); err != nil {
		return fmt.Errorf("désinstaller le service existant: %w", err)
	}
	if err := os.Rename(replacement, target); err != nil {
		return fmt.Errorf("installer le nouveau binaire: %w", err)
	}
	if err := installServiceAt(ctx, target, state, ""); err != nil {
		if cleanupErr := removeServiceAt(ctx, target); cleanupErr != nil {
			return errors.Join(err, fmt.Errorf("nettoyer la première installation: %w", cleanupErr))
		}
		if stageErr := stageUpgradeBinary(replacement); stageErr != nil {
			return errors.Join(err, fmt.Errorf("préparer à nouveau le binaire: %w", stageErr))
		}
		if replaceErr := os.Rename(replacement, target); replaceErr != nil {
			return errors.Join(err, fmt.Errorf("réinstaller le nouveau binaire: %w", replaceErr))
		}
		if retryErr := installServiceAt(ctx, target, state, ""); retryErr != nil {
			return errors.Join(err, fmt.Errorf("réinstaller la nouvelle version: %w", retryErr), removeServiceAt(ctx, target))
		}
	}
	return nil
}

func stageUpgradeBinary(destination string) error {
	path, err := os.Executable()
	if err != nil {
		return err
	}
	source, err := os.Open(path)
	if err != nil {
		return err
	}
	defer source.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(output, source)
	return errors.Join(err, output.Sync(), output.Close())
}
