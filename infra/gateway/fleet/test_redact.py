"""Collection-time redaction tests for the gateway log emitter (Phase 9 Step 9)."""
import importlib.util
import io
import json
import os
import unittest
from contextlib import redirect_stderr

_SPEC = importlib.util.spec_from_file_location(
    "gateway", os.path.join(os.path.dirname(__file__), "gateway.py"))
gateway = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(gateway)


class RedactionTest(unittest.TestCase):
    def test_message_patterns(self):
        self.assertEqual(gateway._redact("upstream Bearer abc.def.ghi rejected"),
                         "upstream Bearer [REDACTED] rejected")
        self.assertEqual(gateway._redact("key fleet_sa_abc123 used"), "key [REDACTED] used")
        self.assertEqual(gateway._redact("password=hunter2"), "password=[REDACTED]")

    def test_context_sensitive_keys(self):
        redacted = gateway._redact_value({"username": "proxyuser", "password": "hunter2", "port": 1080})
        self.assertEqual(redacted["username"], "[REDACTED]")
        self.assertEqual(redacted["password"], "[REDACTED]")
        self.assertEqual(redacted["port"], 1080)

    def test_log_event_never_emits_credentials(self):
        buffer = io.StringIO()
        with redirect_stderr(buffer):
            gateway.log_event("info", "auth failed password=hunter2",
                              password="hunter2", username="proxyuser", note="plain")
        record = json.loads(buffer.getvalue())
        serialized = json.dumps(record)
        self.assertNotIn("hunter2", serialized)
        self.assertNotIn("proxyuser", serialized)
        self.assertIn("[REDACTED]", serialized)
        self.assertEqual(record["context"]["note"], "plain")

    def test_plain_text_unchanged(self):
        self.assertEqual(gateway._redact("dns canary ok 42ms"), "dns canary ok 42ms")


if __name__ == "__main__":
    unittest.main()