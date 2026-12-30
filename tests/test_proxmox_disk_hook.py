import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch


spec = importlib.util.spec_from_file_location(
    "proxmox_disk_hook", Path(__file__).resolve().parents[1] / "scripts/proxmox-disk-hook.py"
)
hook = importlib.util.module_from_spec(spec)
spec.loader.exec_module(hook)


class DiskHookTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        self.job = "A" * 26
        self.sha = "ab" * 32
        self.directory = root / self.job
        self.directory.mkdir()
        (self.directory / "reference.raw").touch()
        self.delta = self.directory / "change.delta"
        self.delta.write_bytes(b"MAWDLT02" + bytes(8) + bytes.fromhex("bc" * 32 + self.sha))
        (self.directory / "disk.json").write_text(json.dumps({
            "jobId": self.job, "kind": "precopy", "reference": "reference.raw",
            "delta": self.delta.name, "sha256": self.sha, "baseSHA256": "bc" * 32,
        }), encoding="utf-8")
        agent = root / "agent"
        agent.touch()
        agent.chmod(0o700)
        self.config = {"agent": str(agent), "targets": {"target": {
            "source": "source", "vmid": 127, "slot": "sata0", "volume": "lab:vm-127-disk-0",
            "partition": 3, "staging": str(root),
        }}}
        self.operation = {"kind": "precopy", "phase": "apply", "jobId": self.job,
                          "migration": {"source": "source", "target": "target", "storage": "lab"}}

    def test_apply_records_the_read_back_hash(self):
        with patch.object(hook, "target_device", return_value="/dev/test"), patch.object(
            hook, "run", return_value=json.dumps({"verifiedSha256": self.sha, "writtenBytes": 512})
        ) as run:
            self.assertEqual(hook.execute(self.config, self.operation), {"sha256": self.sha, "bytesWritten": 512})
            self.assertEqual(run.call_args.args[-2:], ("-target", "/dev/test"))

    def test_target_slot_cannot_be_reconfigured_as_a_cdrom(self):
        target = self.config["targets"]["target"]
        with patch.object(hook, "run", return_value="sata0: lab:vm-127-disk-0,media=cdrom"):
            with self.assertRaises(hook.HookFailure) as failure:
                hook.vm_disk(target, "lab")
            self.assertEqual(failure.exception.code, "disk_binding")

    def test_delta_mismatch_never_calls_the_agent(self):
        self.delta.write_bytes(b"MAWDLT02" + bytes(72))
        with patch.object(hook, "target_device") as device, patch.object(hook, "run") as run:
            with self.assertRaises(ValueError):
                hook.execute(self.config, self.operation)
            device.assert_not_called()
            run.assert_not_called()

    def test_linked_target_requires_the_configured_vm_and_local_node(self):
        target = self.config["targets"]["target"]
        target["connectionId"] = "lab"
        self.operation["phase"] = "preflight"
        linked = {"connectionId": "lab", "node": "pve01", "vmId": 127}
        self.operation["migration"]["proxmoxTarget"] = linked
        with patch.object(Path, "resolve", return_value=Path("/etc/pve/nodes/pve01")), patch.object(
            hook, "vm_action", return_value={}
        ) as action:
            self.assertEqual(hook.execute(self.config, self.operation), {})
            action.assert_called_once()
            action.reset_mock()
            for field, value in [("connectionId", "other"), ("node", "pve02"), ("vmId", 128)]:
                with self.subTest(field=field):
                    self.operation["migration"]["proxmoxTarget"] = dict(linked, **{field: value})
                    with self.assertRaises(hook.HookFailure) as failure:
                        hook.execute(self.config, self.operation)
                    self.assertEqual(failure.exception.code, "target_binding")
            self.operation["migration"]["proxmoxTarget"] = linked
            del target["connectionId"]
            with self.assertRaises(hook.HookFailure) as failure:
                hook.execute(self.config, self.operation)
            self.assertEqual(failure.exception.code, "target_binding")
            action.assert_not_called()

    def test_linked_system_disk_must_match_before_the_adapter_runs(self):
        self.config["targets"]["target"]["connectionId"] = "lab"
        self.operation["phase"] = "preflight"
        disk = {"slot": "sata0", "volume": "lab:vm-127-disk-0"}
        linked = {"connectionId": "lab", "node": "pve01", "vmId": 127, "disk": disk}
        self.operation["migration"]["proxmoxTarget"] = linked
        with patch.object(Path, "resolve", return_value=Path("/etc/pve/nodes/pve01")), patch.object(
            hook, "vm_action", return_value={}
        ) as action:
            self.assertEqual(hook.execute(self.config, self.operation), {"verifiedTargetDisk": disk})
            action.assert_called_once()
            action.reset_mock()
            for mismatched in [dict(disk, slot="sata1"), dict(disk, volume="lab:vm-127-disk-1"), {}]:
                with self.subTest(disk=mismatched):
                    linked["disk"] = mismatched
                    with self.assertRaises(hook.HookFailure) as failure:
                        hook.execute(self.config, self.operation)
                    self.assertEqual(failure.exception.code, "target_binding")
            action.assert_not_called()
            linked["disk"] = dict(disk, slot="sata1")
            self.operation["phase"] = "apply"
            with patch.object(hook, "target_device") as device:
                with self.assertRaises(hook.HookFailure) as failure:
                    hook.execute(self.config, self.operation)
                self.assertEqual(failure.exception.code, "target_binding")
                device.assert_not_called()

    def test_read_only_check_rejects_an_incomplete_target(self):
        self.operation.update(phase="verify", metrics={"sha256": self.sha})
        with patch.object(hook, "target_device", return_value="/dev/test"), patch.object(
            hook, "run", return_value='{"pendingBytes":512}'
        ) as run:
            with self.assertRaisesRegex(ValueError, "no longer matches"):
                hook.execute(self.config, self.operation)
            self.assertEqual(run.call_args.args[-1], "-check")
            run.return_value = json.dumps({"pendingBytes": 0, "verifiedSha256": self.sha})
            self.assertEqual(hook.execute(self.config, self.operation), {"sha256": self.sha})
            self.assertEqual(run.call_args.args[1], "gpt-apply")

    def test_incorrect_disk_binding_fails_before_resolving_the_volume(self):
        target = self.config["targets"]["target"]
        with patch.object(hook, "run", return_value="sata0: lab:vm-127-disk-1,size=80G") as run:
            with self.assertRaisesRegex(ValueError, "binding"):
                hook.target_device(target, "lab")
            run.assert_called_once_with(hook.QM, "config", "127", "--current", "1")

    def test_rejects_a_connected_production_interface(self):
        options = {"net0": "virtio=AA:BB:CC:DD:EE:FF,bridge=vmbr0"}
        with patch.object(hook, "run", return_value="net0: " + options["net0"]):
            with self.assertRaisesRegex(ValueError, "isolated network"):
                hook.require_network_isolation("127", options, {"isolatedNetworks": [{"bridge":"vmbr9","tag":None}]})

    def test_rejects_pending_network_changes(self):
        options = {"net0": "virtio=AA:BB:CC:DD:EE:FF,bridge=vmbr0,link_down=1"}
        with patch.object(hook, "run", return_value="net0: virtio=AA:BB:CC:DD:EE:FF,bridge=vmbr0"):
            with self.assertRaisesRegex(ValueError, "pending"):
                hook.require_network_isolation("127", options, {})

    def test_boot_requires_an_attested_final_hash(self):
        self.operation.update(kind="cutover", phase="boot_target")
        self.operation["migration"]["sourceFenced"] = True
        with patch.object(hook, "vm_disk", return_value=("127", "lab:vm-127-disk-0", {})), patch.object(
            hook, "require_network_isolation"
        ), patch.object(hook, "job_manifest", return_value=(self.directory, {"sha256": self.sha})), patch.object(
            hook, "run", side_effect=["status: stopped", "", "status: running"]
        ) as run:
            with self.assertRaisesRegex(ValueError, "verified final SHA-256"):
                hook.execute(self.config, self.operation)
            run.assert_called_once_with(hook.QM, "status", "127")
            self.operation["metrics"] = {"sha256": self.sha}
            run.reset_mock(side_effect=True)
            run.side_effect = ["status: stopped", "", "status: running"]
            self.assertEqual(hook.execute(self.config, self.operation), {})
            self.assertEqual(run.call_args_list[1].args, (hook.QM, "start", "127"))

    def test_cutover_estimate_includes_the_source_cycle(self):
        self.operation.update(kind="cutover", phase="check_cutover")
        self.operation["migration"].update(lastRehearsal={"seconds": 8.1},
                                           generation={"captureAndTransferMillis": 3900})
        self.config["targets"]["target"]["cutoverMinimumSeconds"] = 10
        with patch.object(hook, "vm_disk", return_value=("127", "lab:vm-127-disk-0", {})), patch.object(
            hook, "require_network_isolation"
        ), patch.object(hook, "resolve_device"), patch.object(hook, "run", return_value="status: stopped"):
            self.assertEqual(hook.execute(self.config, self.operation), {"estimatedDowntimeMillis": 12000})

    def test_precopy_preflight_checks_agent_and_staging(self):
        self.operation["phase"] = "preflight"
        self.operation["migration"]["proxmoxTarget"] = None
        target = self.config["targets"]["target"]
        with patch.object(hook, "vm_disk", return_value=("127", target["volume"], {})), patch.object(
            hook, "require_network_isolation"
        ), patch.object(hook, "resolve_device"), patch.object(hook, "run", return_value="status: stopped"):
            self.assertEqual(hook.execute(self.config, self.operation), {})
            with patch.object(hook.os, "access", return_value=False):
                with self.assertRaises(hook.HookFailure) as failure:
                    hook.execute(self.config, self.operation)
                self.assertEqual(failure.exception.code, "target_agent")
            target["staging"] = str(self.delta)
            with self.assertRaises(hook.HookFailure) as failure:
                hook.execute(self.config, self.operation)
            self.assertEqual(failure.exception.code, "target_staging")

    def test_linked_preflight_checks_the_prepared_gpt(self):
        target = self.config["targets"]["target"]
        target["connectionId"] = "lab"
        size = 72 * 1024**3
        disk = {"slot": target["slot"], "volume": target["volume"]}
        self.operation["phase"] = "preflight"
        self.operation["migration"].update(
            proxmoxTarget={"connectionId": "lab", "node": "pve01", "vmId": 127, "disk": disk},
            inventory={"diskBytes": size},
        )
        with patch.object(hook, "check_linked_target"), patch.object(
            hook, "vm_disk", return_value=("127", target["volume"], {})
        ), patch.object(hook, "require_network_isolation"), patch.object(
            hook, "resolve_device", return_value="/dev/test"
        ), patch.object(hook, "run") as run:
            ready = {"diskBytes": size, "partitions": [{"number": 3, "kind": "basic-data"}]}
            run.side_effect = ["status: stopped", json.dumps(ready)]
            self.assertEqual(hook.execute(self.config, self.operation), {"verifiedTargetDisk": disk})
            agent = str(Path(self.config["agent"]).resolve())
            self.assertEqual(run.call_args.args, (agent, "gpt-info", "-target", "/dev/test"))
            run.side_effect = ["status: stopped", json.dumps(dict(ready, diskBytes=size - 512))]
            with self.assertRaises(hook.HookFailure) as failure:
                hook.execute(self.config, self.operation)
            self.assertEqual(failure.exception.code, "disk_size_mismatch")
            for missing in (None, {}, {"diskBytes": 0}, {"diskBytes": True}):
                self.operation["migration"]["inventory"] = missing
                run.side_effect = ["status: stopped", json.dumps(ready)]
                with self.assertRaises(hook.HookFailure) as failure:
                    hook.execute(self.config, self.operation)
                self.assertEqual(failure.exception.code, "source_disk_size_missing")
            self.operation["migration"]["inventory"] = {"diskBytes": size}
            for invalid in (dict(ready, partitions=[]),
                            subprocess.CalledProcessError(1, "gpt-info")):
                with self.subTest(layout=invalid):
                    run.side_effect = ["status: stopped", json.dumps(invalid) if isinstance(invalid, dict) else invalid]
                    with self.assertRaises(hook.HookFailure) as failure:
                        hook.execute(self.config, self.operation)
                    self.assertEqual(failure.exception.code, "disk_unprepared")

    def test_rehearsal_refuses_to_reuse_the_migration_vm(self):
        self.operation.update(kind="rehearsal", phase="prepare_rehearsal")
        self.config["targets"]["target"]["rehearsal"] = {"vmid": 127, "volume": "lab:vm-127-disk-1"}
        with patch.object(hook, "run") as run:
            with self.assertRaisesRegex(ValueError, "distinct"):
                hook.execute(self.config, self.operation)
            run.assert_not_called()

    def test_rehearsal_uses_the_starting_hash_after_an_interrupted_precopy(self):
        self.operation.update(kind="rehearsal", phase="rehearse_delta")
        self.operation["migration"]["generation"] = {
            "jobId": self.job, "final": False, "metrics": {"sha256": self.sha, "bytesWritten": 512},
        }
        volume = "lab:vm-901-disk-0"
        self.config["targets"]["target"]["rehearsal"] = {
            "vmid": 901, "slot": "sata0", "volume": volume, "storage": "lab",
        }
        report = json.dumps({"verifiedSha256": self.sha, "writtenBytes": 1536})
        device = "/dev/test"
        with patch.object(hook, "vm_disk", return_value=("901", volume, {})), patch.object(
            hook, "require_network_isolation"
        ), patch.object(hook, "resolve_device", return_value=device), patch.object(
            hook, "run", side_effect=["status: stopped", report]
        ) as run:
            self.assertEqual(hook.execute(self.config, self.operation), {"sha256": self.sha, "bytesWritten": 1536})
            self.assertEqual(run.call_args.args[-4:], ("-expected-target-sha256", "bc" * 32, "-target", device))
            run.side_effect = ["status: stopped", subprocess.CalledProcessError(3, "gpt-apply-direct")]
            with self.assertRaises(hook.HookFailure) as failure:
                hook.execute(self.config, self.operation)
            self.assertEqual(failure.exception.code, "rehearsal_seed")


if __name__ == "__main__":
    unittest.main()
