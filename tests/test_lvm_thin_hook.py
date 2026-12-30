import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch


SPEC = importlib.util.spec_from_file_location(
    "lvm_thin_hook", Path(__file__).resolve().parents[1] / "scripts" / "lvm-thin-hook.py"
)
hook = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(hook)


class ThinHookTests(unittest.TestCase):
    def setUp(self):
        self.pool = object.__new__(hook.Pool)
        self.pool.mapper = "group-pool-tpool"
        self.pool.metadata = Path("/dev/mapper/group-pool_tmeta")
        self.pool.chunk = 65536
        self.source = {"name": "source", "thin": "1"}
        self.target = {"name": "target", "thin": "2"}
        self.pool.info = {"source": self.source, "target": self.target}.get

    def mappings(self, xml):
        return patch.object(hook, "run", side_effect=[
            "0 128 thin-pool 1 1/5 1/5 - rw",
            "",
            xml,
            "",
        ])

    def test_only_different_and_one_sided_mappings_require_reads(self):
        xml = ('<superblock data_block_size="128"><diff left="1" right="2">'
               '<same begin="0" length="1"/><left_only begin="2" length="1"/>'
               '<right_only begin="3" length="1"/><different begin="4" length="1"/>'
               '</diff></superblock>')
        with self.mappings(xml) as command:
            ranges = self.pool.differences(self.source, self.target, 5 * 65536)
        self.assertEqual(ranges, [(2 * 65536, 65536), (3 * 65536, 65536), (4 * 65536, 65536)])
        self.assertEqual(command.call_args.args[-1], "release_metadata_snap")

    def test_rejects_mapping_outside_disk_and_releases_metadata(self):
        xml = ('<superblock data_block_size="128"><diff left="1" right="2">'
               '<different begin="4" length="2"/></diff></superblock>')
        with self.mappings(xml) as command, self.assertRaisesRegex(ValueError, "extent"):
            self.pool.differences(self.source, self.target, 5 * 65536)
        self.assertEqual(command.call_args.args[-1], "release_metadata_snap")

    def test_copy_and_readback_including_zeroes(self):
        with tempfile.TemporaryDirectory() as work:
            source, target = Path(work) / "source", Path(work) / "target"
            source.write_bytes(b"abcd" + bytes(4))
            target.write_bytes(b"abcdEFGH")
            ranges = [(4, 4)]
            with self.assertRaisesRegex(ValueError, "range differs"):
                hook.use_ranges(source, target, ranges)
            with patch.object(hook, "run") as command:
                hook.use_ranges(source, target, ranges, write=True)
            command.assert_called_once_with("/usr/sbin/blockdev", "--flushbufs", str(target))
            hook.use_ranges(source, target, ranges)
            self.assertEqual(source.read_bytes(), target.read_bytes())


    def test_incremental_manifest_matches_complete_read(self):
        with tempfile.TemporaryDirectory() as work, patch.object(hook, "IO_SIZE", 4):
            baseline = Path(work) / "baseline"
            source, target = Path(work) / "source", Path(work) / "target"
            baseline.write_bytes(b"aaaaBBBBcc")
            source.write_bytes(b"aaaaDDDDzz")
            target.write_bytes(b"aaaaDDDDcc")
            hashes = hook.block_manifest(baseline, 10)
            with self.assertRaisesRegex(ValueError, "target block differs"):
                hook.verify_manifest(source, target, 10, hashes.copy(), [(8, 2)])
            target.write_bytes(source.read_bytes())
            self.assertEqual(hook.verify_manifest(source, target, 10, hashes, [(5, 1), (8, 2)]), 6)
            self.assertEqual(hook.manifest_digest(10, hashes),
                             hook.manifest_digest(10, hook.block_manifest(target, 10)))

    def test_mft_validation_compares_candidates_with_full_manifest(self):
        block = hook.IO_SIZE
        self.pool.device = lambda volume: Path("/dev") / volume["name"]
        baseline = {"volume": self.source, "blocks": ["a", "b", "c"]}
        current_hashes = ["a", "changed", "c"]
        for offsets, count, status, missing, extra in (
            ([block], 1, "matched", [], []),
            ([2 * block], 1, "mismatch", [block], [2 * block]),
            ([block, block], 2, "unavailable", [], []),
            ([block], True, "unavailable", [], []),
        ):
            with self.subTest(offsets=offsets, count=count):
                report = json.dumps({
                    "provider": "ntfs-mft-offline", "diskBytes": 3 * block,
                    "sectorSize": 512, "candidateBlockCount": count,
                    "candidateBlockOffsets": offsets,
                })
                with patch.object(hook, "check_geometry", return_value=3 * block), \
                     patch.object(hook, "run", side_effect=["512", report]):
                    result = hook.validate_precopy_mft(
                        Path("/migrationagent"), self.pool, baseline,
                        self.target, 3 * block, current_hashes,
                    )
                self.assertEqual(result["status"], status)
                self.assertEqual(result["generationSource"], "full_scan")
                self.assertEqual(result["actualBlocks"], 1)
                if status == "unavailable":
                    self.assertNotIn("candidateBlocks", result)
                else:
                    self.assertEqual(result["missedOffsets"], missing)
                    self.assertEqual(result["falsePositiveOffsets"], extra)

    def test_mft_validation_rejects_non_integer_geometry(self):
        size = hook.IO_SIZE
        self.pool.device = lambda volume: Path("/dev") / volume["name"]
        baseline = {"volume": self.source, "blocks": ["before"]}
        valid = {
            "provider": "ntfs-mft-offline", "diskBytes": size, "sectorSize": 512,
            "candidateBlockCount": 1, "candidateBlockOffsets": [0],
        }
        for field in ("diskBytes", "sectorSize"):
            with self.subTest(field=field):
                report = json.dumps({**valid, field: float(valid[field])})
                with patch.object(hook, "check_geometry", return_value=size), \
                     patch.object(hook, "run", side_effect=["512", report]):
                    result = hook.validate_precopy_mft(
                        Path("/migrationagent"), self.pool, baseline,
                        self.target, size, ["after"],
                    )
                self.assertEqual(result["status"], "unavailable")
                self.assertEqual(result["generationSource"], "full_scan")
                self.assertEqual(result["actualBlocks"], 1)

    def test_mft_validation_counts_changed_partial_final_block(self):
        sector = 4096
        block = hook.IO_SIZE
        size = block + sector
        self.pool.device = lambda volume: Path("/dev") / volume["name"]
        baseline = {"volume": self.source, "blocks": ["same", "before"]}
        report = json.dumps({
            "provider": "ntfs-mft-offline", "diskBytes": size, "sectorSize": sector,
            "candidateBlockCount": 0, "candidateBlockOffsets": [],
        })
        with patch.object(hook, "check_geometry", return_value=size), \
             patch.object(hook, "run", side_effect=[str(sector), report]) as command:
            result = hook.validate_precopy_mft(
                Path("/migrationagent"), self.pool, baseline,
                self.target, size, ["same", "after"],
            )
            self.assertEqual(command.call_args.args[-2:], ("-sector-size", "4096"))
        self.assertEqual(result["status"], "mismatch")
        self.assertEqual(result["generationSource"], "full_scan")
        self.assertEqual(result["actualBlocks"], 1)
        self.assertEqual(result["missedBlocks"], 1)
        self.assertEqual(result["missedOffsets"], [block])

        with patch.object(hook, "run") as command, \
             self.assertRaisesRegex(ValueError, "complete disk manifests"):
            hook.validate_precopy_mft(
                Path("/migrationagent"), self.pool, baseline,
                self.target, size, ["same"],
            )
        command.assert_not_called()

    def rollback_case(self, work, *, target_state="running", target_net=False,
                      source_state="stopped", target_binding="vm-143-disk-2",
                      proof_readonly=True, production=False, corrupt_manifest=False):
        state = Path(work) / "state"
        state.mkdir(mode=0o700, exist_ok=True)
        source = {"name": "vm-128-disk-1", "uuid": "s", "thin": "1", "readonly": False}
        target = {"name": "vm-143-disk-2", "uuid": "t", "thin": "2", "readonly": False}
        proof = {"name": "mthin-final-CUTOVERJOB", "uuid": "p", "thin": "3", "readonly": proof_readonly}
        volumes = {volume["name"]: volume for volume in (source, target, proof)}
        blocks = [hashlib.sha256(b"data").hexdigest()]
        final = hook.manifest_digest(4, blocks)
        record = {
            "migration": "M1", "kind": "cutover", "generation": "PRECOPYJOB",
            "origin": {"name": "mthin-ready-CUTOVERJOB", "uuid": "o", "thin": "4", "readonly": True},
            "volume": target, "proof": proof, "size": 4, "blocks": blocks,
            "manifest": "0" * 64 if corrupt_manifest else final,
        }
        (state / "CUTOVERJOB.json").write_text(json.dumps(record))
        config = {
            "storage": "F-SSD02", "volumeGroup": "SSD02", "thinPool": "SSD02",
            "source": "src", "target": "tgt", "sourceDisk": "vm-128-disk-1",
            "sourceVM": {"vmId": 128, "name": "source", "diskIndex": 1},
            "targetVM": {"vmId": 143, "name": "target", "diskIndex": 2},
            "rehearsalVM": {"vmId": 145, "name": "rehearsal", "diskIndex": 2},
            "stateDirectory": str(state),
        }
        migration = {
            "id": "M1", "source": "src", "target": "tgt", "storage": "F-SSD02",
            "sourceFenced": True, "productionOnTarget": production,
            "generation": {"jobId": "PRECOPYJOB", "final": False,
                           "metrics": {"diskManifestSha256": "f" * 64}},
        }
        operation = {"migration": migration, "jobId": "ROLLBACKJOB",
                     "kind": "rollback", "phase": "isolate_target", "metrics": {}}
        status = {"128": source_state, "143": target_state}
        commands = []

        def fake_run(*args, timeout=60):
            commands.append(args)
            if args[:2] == ("/usr/sbin/qm", "config"):
                vmid = args[2]
                values = [f"name: {'source' if vmid == '128' else 'target'}", "onboot: 0"]
                if vmid == "128":
                    values.append("scsi0: F-SSD02:vm-128-disk-1,size=62G")
                else:
                    values.append(f"scsi0: F-SSD02:{target_binding},size=62G")
                    if target_net:
                        values.append("net0: virtio=AA:BB:CC:DD:EE:FF,bridge=vmbr0")
                return "\n".join(values)
            if args[:2] == ("/usr/sbin/qm", "status"):
                return "status: " + status[args[2]]
            if args[:2] == ("/usr/sbin/qm", "shutdown"):
                status[args[2]] = "stopped"
                return ""
            raise AssertionError(f"unexpected command {args}")

        pool = type("FakePool", (), {"storage": "F-SSD02", "mapper": "group-pool-tpool",
                                     "info": staticmethod(volumes.get)})()
        with patch.object(hook, "LOCK_DIRECTORY", Path(work)), \
                patch.object(hook, "Pool", return_value=pool), \
                patch.object(hook, "run", side_effect=fake_run):
            result = hook.execute(config, operation)
        return result, commands, status

    def test_rollback_stops_running_target_and_preserves_proof(self):
        with tempfile.TemporaryDirectory() as work:
            result, commands, status = self.rollback_case(work)
        self.assertEqual(result, {})
        shutdown = [c for c in commands if c[:2] == ("/usr/sbin/qm", "shutdown")]
        self.assertEqual(len(shutdown), 1)
        self.assertEqual(shutdown[0][2:], ("143", "--timeout", "90", "--forceStop", "0"))
        self.assertEqual(status, {"128": "stopped", "143": "stopped"})

    def test_rollback_is_idempotent_when_target_already_stopped(self):
        with tempfile.TemporaryDirectory() as work:
            result, commands, status = self.rollback_case(work, target_state="stopped")
        self.assertEqual(result, {})
        self.assertFalse([c for c in commands if c[:2] == ("/usr/sbin/qm", "shutdown")])
        self.assertEqual(status, {"128": "stopped", "143": "stopped"})

    def test_rollback_rejects_non_isolated_target_before_shutdown(self):
        with tempfile.TemporaryDirectory() as work, self.assertRaisesRegex(ValueError, "isolated"):
            self.rollback_case(work, target_net=True)

    def test_rollback_rejects_changed_target_binding(self):
        with tempfile.TemporaryDirectory() as work, self.assertRaisesRegex(ValueError, "destination disk changed"):
            self.rollback_case(work, target_binding="vm-143-disk-9")

    def test_rollback_rejects_changed_proof_and_running_source(self):
        with tempfile.TemporaryDirectory() as work:
            with self.assertRaisesRegex(ValueError, "proof missing or changed"):
                self.rollback_case(work, proof_readonly=False)
            with self.assertRaisesRegex(ValueError, "VM must be stopped"):
                self.rollback_case(work, source_state="running")

    def test_rollback_rejects_production_and_corrupted_record(self):
        with tempfile.TemporaryDirectory() as work:
            with self.assertRaisesRegex(ValueError, "migration differs"):
                self.rollback_case(work, production=True)
            with self.assertRaisesRegex(ValueError, "record mismatch"):
                self.rollback_case(work, corrupt_manifest=True)


if __name__ == "__main__":
    unittest.main()
