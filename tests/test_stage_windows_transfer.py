import importlib.util
import json
import tempfile
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location(
    "stage_windows_transfer", Path(__file__).resolve().parents[1] / "scripts/stage-windows-transfer.py"
)
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class StageTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        self.receiver, self.staging = root / "receiver", root / "staging"
        self.receiver.mkdir()
        self.staging.mkdir()
        self.job = "A" * 26
        self.operation = {"jobId": self.job, "kind": "precopy", "phase": "transfer", "migration": {}}
        self.receipt = {"jobId": self.job, "kind": "precopy", "sha256": "ab" * 32,
                        "referenceSHA256": "ac" * 32, "deltaSHA256": "ad" * 32,
                        "baseSHA256": "ae" * 32, "bytesSent": 80}
        (self.receiver / (self.receipt["referenceSHA256"] + ".blob")).write_bytes(b"reference")
        self.blob = self.receiver / (self.receipt["deltaSHA256"] + ".blob")
        self.blob.write_bytes(b"MAWDLT02" + bytes(8) + bytes.fromhex(self.receipt["baseSHA256"] + self.receipt["sha256"]))

    def test_publishes_only_completed_blobs_and_retries(self):
        for _ in range(2):
            self.assertEqual(module.stage(self.receiver, self.staging, self.operation, self.receipt),
                             {"bytesSent": 80})
        directory = self.staging / self.job
        self.assertTrue((directory / "windows.delta").samefile(self.blob))
        manifest = json.loads((directory / "disk.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest["sha256"], self.receipt["sha256"])

    def test_rejects_a_receipt_for_another_job(self):
        self.receipt["jobId"] = "B" * 26
        with self.assertRaises(ValueError):
            module.stage(self.receiver, self.staging, self.operation, self.receipt)
        self.assertFalse((self.staging / self.job).exists())

    def test_rejects_incorrect_delta_before_manifest_publication(self):
        self.blob.write_bytes(b"MAWDLT02" + bytes(72))
        with self.assertRaises(ValueError):
            module.stage(self.receiver, self.staging, self.operation, self.receipt)
        self.assertFalse((self.staging / self.job / "disk.json").exists())

    def test_only_the_preceding_verified_generation_can_supply_the_reference(self):
        preceding_job = "B" * 26
        previous = self.staging / preceding_job
        previous.mkdir()
        reference = previous / "generation.raw"
        reference.write_bytes(b"verified generation")
        digest = self.receipt["baseSHA256"]
        (previous / "disk.json").write_text(json.dumps({
            "jobId": preceding_job, "kind": "precopy", "sha256": digest,
        }), encoding="utf-8")
        self.operation["migration"]["generation"] = {
            "jobId": preceding_job, "final": False, "metrics": {"sha256": digest},
        }
        self.receipt.update(referenceSHA256=None, baseGenerationJobId=preceding_job)
        self.assertEqual(module.stage(self.receiver, self.staging, self.operation, self.receipt),
                         {"bytesSent": 80})
        self.assertTrue((self.staging / self.job / "reference.raw").samefile(reference))
        self.operation["migration"]["generation"]["metrics"]["sha256"] = "cd" * 32
        with self.assertRaisesRegex(ValueError, "verified generation"):
            module.stage(self.receiver, self.staging, self.operation, self.receipt)


if __name__ == "__main__":
    unittest.main()
