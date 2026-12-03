"""DH-T-PYSDK-8: the wire module round-trips the samples Go writes from Go values
(tests/samples/messages.json, kept current by samples_test.go)."""

import copy
import json
import unittest
from pathlib import Path

from dsh_sdk import ProtocolError, wire

SAMPLES = json.loads(Path(__file__).with_name("samples").joinpath("messages.json").read_text(encoding="utf-8"))


class GoSamplesTest(unittest.TestCase):
    def test_every_sample_round_trips_to_equal_json(self):
        self.assertGreaterEqual(len(SAMPLES), 10)
        for name, samples in SAMPLES.items():
            cls = getattr(wire, name)
            for i, sample in enumerate(samples):
                with self.subTest(f"{name}[{i}]"):
                    self.assertEqual(cls.from_wire(copy.deepcopy(sample)).to_wire(), sample)

    def test_unknown_field_is_ignored(self):
        for name, samples in SAMPLES.items():
            with self.subTest(name):
                cls = getattr(wire, name)
                self.assertEqual(cls.from_wire(dict(samples[0], futureField=[1])).to_wire(), samples[0])

    def test_broken_samples_raise_protocol_error(self):
        note = SAMPLES["RunCompletedNotification"][0]
        broken = (
            {k: v for k, v in note.items() if k != "lastSeq"},  # required field missing
            dict(note, firstSeq="3"),  # wrong type
            dict(note, run={"kind": "job", "messageId": "m1"}),  # outside the enum
        )
        for msg in broken:
            with self.subTest(msg), self.assertRaises(ProtocolError):
                wire.RunCompletedNotification.from_wire(msg)


if __name__ == "__main__":
    unittest.main()
