package controller

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

type mftPrecopyCase struct {
	name, image, status                        string
	actual, candidates, missed, falsePositives int64
	extraCandidateMiB                          int64
	sectorSize                                 int
	parseError                                 string
	failMFT                                    bool
}

func TestOfflinePrecopyFallsBackOnMFTDifferences(t *testing.T) {
	testOfflineMFTPrecopy(t, []mftPrecopyCase{
		{name: "named-stream", image: "named-stream", status: "mismatch", actual: 3, missed: 3},
		{name: "nonresident-64k", image: "nonresident-64k", status: "mismatch", actual: 3, missed: 3},
		{name: "partition-gap", image: "partition-gap", status: "mismatch", actual: 1, missed: 1},
		{name: "resident-and-gap", image: "resident-and-gap", status: "mismatch", actual: 2, candidates: 1, missed: 1},
		{name: "false-positive", image: "resident-overwrite", status: "mismatch", actual: 1, candidates: 2, falsePositives: 1, extraCandidateMiB: 65},
		{name: "omission-and-false-positive", image: "resident-and-gap", status: "mismatch", actual: 2, candidates: 2, missed: 1, falsePositives: 1, extraCandidateMiB: 66},
		{name: "native-4k", image: "resident-and-gap-4k", status: "mismatch", actual: 2, candidates: 1, missed: 1, sectorSize: 4096},
		{name: "corrupt-usa-4k", image: "corrupt-usa-4k", status: "unavailable", actual: 1, sectorSize: 4096, parseError: "update sequence array mismatch"},
		{name: "native-4k-match", image: "resident-overwrite-4k", status: "matched", actual: 1, candidates: 1, sectorSize: 4096},
		{name: "nonresident-4k", image: "nonresident-4k", status: "mismatch", actual: 3, missed: 3, sectorSize: 4096},
		{name: "nonresident-extension-4k", image: "nonresident-extension-4k", status: "matched", actual: 4, candidates: 4, sectorSize: 4096},
		{name: "nonresident-truncation-4k", image: "nonresident-truncation-4k", status: "matched", actual: 2, candidates: 2, sectorSize: 4096},
	})
}

func TestOfflinePrecopyKeepsFullScanOnMFTMatchOrFailure(t *testing.T) {
	testOfflineMFTPrecopy(t, []mftPrecopyCase{
		{name: "identical-images", image: "base", status: "matched"},
		{name: "resident-overwrite", image: "resident-overwrite", status: "matched", actual: 1, candidates: 1},
		{name: "corrupt-mft-record", image: "corrupt-mft", status: "unavailable", actual: 1},
		{name: "candidate-command-failed", image: "partition-gap", status: "unavailable", actual: 1, failMFT: true},
	})
}

func testOfflineMFTPrecopy(t *testing.T, cases []mftPrecopyCase) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds the agent and generates local NTFS images")
	}
	for _, tool := range []string{"go", "/usr/bin/python3", "mkntfs", "ntfscp", "sfdisk", "cmp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("offline NTFS integration test requires %s: %v", tool, err)
		}
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	run := func(t *testing.T, cwd, name string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir = cwd
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, output)
		}
	}
	fixture := filepath.Join(repo, "internal/controller/testdata/mft-omissions.py")
	run(t, dir, "/usr/bin/python3", fixture)
	agent := filepath.Join(dir, "migrationagent")
	run(t, repo, "go", "build", "-o", agent, "./cmd/migrationagent")
	hookScript, err := os.ReadFile(filepath.Join(repo, "scripts/offline-disk-hook.py"))
	if err != nil {
		t.Fatal(err)
	}

	native4KGenerated := false
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caseDir := t.TempDir()
			work := filepath.Join(caseDir, "work")
			destination := filepath.Join(caseDir, "destination")
			for _, path := range []string{work, destination} {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			hook := filepath.Join(caseDir, "offline-disk-hook.py")
			if err := os.WriteFile(hook, hookScript, 0700); err != nil {
				t.Fatal(err)
			}
			caseAgent := agent
			if tc.failMFT || tc.falsePositives != 0 {
				caseAgent = filepath.Join(caseDir, "migrationagent")
				mftCommand := "exit 1"
				if tc.falsePositives != 0 {
					// Append an unchanged block to the real MFT report.
					mftCommand = `"$0.real" "$@" > "$0.json" || exit $?
exec /usr/bin/python3 -c '
import json, sys
with open(sys.argv[1]) as stream:
    report = json.load(stream)
report["candidateBlockOffsets"].append(int(sys.argv[2]) * 1024 * 1024)
report["candidateBlockCount"] += 1
print(json.dumps(report))
' "$0.json" ` + strconv.FormatInt(tc.extraCandidateMiB, 10)
				}
				wrapper := "#!/bin/sh\nif [ \"$1\" = mft-diff-offline ]; then\n" +
					mftCommand + "\nfi\nexec \"$0.real\" \"$@\"\n"
				if err := os.Symlink(agent, caseAgent+".real"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(caseAgent, []byte(wrapper), 0700); err != nil {
					t.Fatal(err)
				}
			}
			sector := 512
			base := filepath.Join(dir, "base.raw")
			if tc.sectorSize != 0 {
				if !native4KGenerated {
					help, err := exec.CommandContext(t.Context(), "sfdisk", "--help").Output()
					if err != nil || !bytes.Contains(help, []byte("--sector-size")) {
						t.Skip("native 4 KiB GPT fixture requires sfdisk --sector-size")
					}
					run(t, dir, "/usr/bin/python3", fixture, "--native-4k")
					native4KGenerated = true
				}
				sector = tc.sectorSize
				base = filepath.Join(dir, "base-4k.raw")
			}
			baseSHA := digestMFTTestImage(t, base)
			final := filepath.Join(dir, tc.image+".raw")
			finalSHA := digestMFTTestImage(t, final)
			if tc.parseError != "" {
				cmd := exec.CommandContext(t.Context(), agent, "mft-diff-offline", "-candidates-only",
					"-sector-size", strconv.Itoa(sector), "-base", base, "-current", final)
				output, err := cmd.CombinedOutput()
				if err == nil || !bytes.Contains(output, []byte(tc.parseError)) {
					t.Fatalf("expected MFT rejection containing %q, got %v: %s", tc.parseError, err, output)
				}
			}
			config, err := json.Marshal(map[string]any{
				"agent": caseAgent,
				"targets": map[string]any{"local": map[string]any{
					"source": "synthetic-ntfs", "storage": "raw", "sectorSize": sector,
					"baseImage": base, "baseSHA256": baseSHA,
					"sourceImage": final, "sourceSHA256": finalSHA,
					"work": work, "destination": destination, "mftValidation": true,
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(caseDir, "offline-disk-hook.json"), config, 0600); err != nil {
				t.Fatal(err)
			}

			hooks := Hooks{"preflight": hook, "capture": hook, "transfer": hook, "apply": hook, "verify": hook}
			engine := NewEngine(new(MemoryStore), hooks, false)
			handler := NewHandler(engine, map[string]Account{
				"replicator": {Password: "test-password-replicator", Role: "replicate"},
			}, false)
			migration := fromJSON[Migration](t, request(t, handler, "POST", "/v1/migrations",
				`{"name":"Offline MFT","source":"synthetic-ntfs","target":"local","storage":"raw","budgetSeconds":300}`,
				"", "replicator", 201))
			path := "/v1/migrations/" + migration.ID + "/jobs"
			queued := fromJSON[Job](t, request(t, handler, "POST", path,
				`{"kind":"precopy"}`, "mft-precopy", "replicator", 202))
			runQueued(t, engine)
			dashboard := fromJSON[Dashboard](t, request(t, handler, "GET", "/v1/dashboard", "", "", "replicator", 200))
			if len(dashboard.Jobs) != 1 || len(dashboard.Migrations) != 1 {
				t.Fatalf("unexpected dashboard: %+v", dashboard)
			}
			job := dashboard.Jobs[0]
			generation := dashboard.Migrations[0].Generation
			if job.ID != queued.ID || job.State != "succeeded" || generation == nil ||
				generation.Final || generation.JobID != job.ID || generation.Metrics.SHA256 != finalSHA {
				t.Fatalf("expected a verified precopy generation, got job %+v, generation %+v", job, generation)
			}
			const imageSize = 134 * 1024 * 1024
			if job.Metrics.BytesRead != 2*imageSize || job.Metrics.BytesWritten != imageSize ||
				job.Metrics.BytesChanged != tc.actual*1024*1024 {
				t.Fatalf("unexpected full-disk metrics: %+v", job.Metrics)
			}

			expectedReport := MFTValidationSummary{
				Status: tc.status, GenerationSource: "full_scan",
				ActualBlocks: tc.actual, CandidateBlocks: tc.candidates, MissedBlocks: tc.missed, FalsePositiveBlocks: tc.falsePositives,
			}
			for _, report := range []*MFTValidationSummary{job.Metrics.MFTValidation, generation.Metrics.MFTValidation} {
				if report == nil || *report != expectedReport {
					t.Fatalf("expected MFT summary %+v in job and generation, got %+v", expectedReport, report)
				}
			}
			export, err := json.Marshal(dashboard)
			if err != nil {
				t.Fatal(err)
			}
			exportPath := filepath.Join(caseDir, "dashboard.json")
			if err := os.WriteFile(exportPath, export, 0600); err != nil {
				t.Fatal(err)
			}
			command := exec.CommandContext(t.Context(), "/usr/bin/python3",
				filepath.Join(repo, "scripts/lvm-thin-hook.py"), "migration-status", exportPath, job.ID)
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("migration status: %v\n%s", err, output)
			}
			var status struct {
				MFTValidation *MFTValidationSummary `json:"mftValidation"`
			}
			if err := json.Unmarshal(output, &status); err != nil {
				t.Fatal(err)
			}
			if status.MFTValidation == nil || *status.MFTValidation != expectedReport {
				t.Fatalf("unexpected MFT summary: %s", output)
			}

			data, err := os.ReadFile(filepath.Join(work, job.ID, "mft-validation.json"))
			if err != nil {
				t.Fatal(err)
			}
			var validation struct {
				Mode                 string
				Status               string
				DeltaSource          string
				ActualBlocks         int64
				CandidateBlocks      int64
				MissedBlocks         int64
				FalsePositiveBlocks  int64
				FalsePositiveOffsets []int64
				MissedOffsets        []int64
			}
			if err := json.Unmarshal(data, &validation); err != nil {
				t.Fatal(err)
			}
			if validation.Mode != "validation" || validation.Status != tc.status ||
				validation.DeltaSource != "full_scan" || validation.ActualBlocks != tc.actual ||
				validation.MissedBlocks != tc.missed || validation.CandidateBlocks != tc.candidates ||
				validation.FalsePositiveBlocks != tc.falsePositives {
				t.Fatalf("expected MFT summary %+v in validation evidence, got %s", expectedReport, data)
			}
			if tc.falsePositives != 0 && (len(validation.FalsePositiveOffsets) != 1 ||
				validation.FalsePositiveOffsets[0] != tc.extraCandidateMiB*1024*1024) {
				t.Fatalf("expected the unchanged block at %d MiB in validation evidence: %s", tc.extraCandidateMiB, data)
			}
			if (tc.image == "resident-and-gap" || tc.image == "resident-and-gap-4k") && (len(validation.MissedOffsets) != 1 ||
				validation.MissedOffsets[0] != 65*1024*1024) {
				t.Fatalf("expected the modified block at 65 MiB in validation evidence: %s", data)
			}
			run(t, caseDir, "cmp", filepath.Join(destination, job.ID, "candidate.raw"), final)
		})
	}
}

func digestMFTTestImage(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(hash.Sum(nil))
}
