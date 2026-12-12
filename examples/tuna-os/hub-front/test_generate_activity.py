#!/usr/bin/env python3
"""Unit tests for generate-activity.py (pure transforms, no network)."""

import unittest

from generate_activity import build_activity, is_tuna_hive, spoke_name

REEF = {
    "id": "byo-hanthor--reef",
    "org": "tuna-os",
    "projectName": "TunaOS",
    "dashboardUrl": "https://reef.tunaos.org",
    "acmmLevel": 5,
    "governorMode": "BUSY",
    "agents": [
        {"name": "scanner", "paused": False},
        {"name": "reviewer", "paused": True},
    ],
    "repoActivity": [
        {
            "repo": "tuna-os/tunaos",
            "issues": {"count": 3, "newestAt": "2026-12-12T10:00:00Z"},
        }
    ],
}

KUBESTELLAR = {
    "id": "hosted-kubestellar-hive-ojv6",
    "org": "hivecommons",
    "dashboardUrl": "https://hosted-kubestellar-hive-ojv6.hive.hivecommons.dev",
    "agents": [],
}


class TestIsTunaHive(unittest.TestCase):
    def test_org_tuna_os(self):
        self.assertTrue(is_tuna_hive(REEF))

    def test_byo_hanthor_prefix(self):
        self.assertTrue(is_tuna_hive({"id": "byo-hanthor--school", "org": "tuna-os"}))
        self.assertTrue(is_tuna_hive({"id": "byo-hanthor--school"}))

    def test_tunaos_host(self):
        self.assertTrue(is_tuna_hive({"id": "x", "dashboardUrl": "https://school.tunaos.org"}))

    def test_non_tuna(self):
        self.assertFalse(is_tuna_hive(KUBESTELLAR))
        self.assertFalse(is_tuna_hive({}))


class TestSpokeName(unittest.TestCase):
    def test_host_first_label(self):
        self.assertEqual(spoke_name(REEF), "reef")

    def test_falls_back_to_project_name(self):
        self.assertEqual(spoke_name({"projectName": "TunaOS"}), "TunaOS")
        self.assertEqual(spoke_name({"id": "byo-hanthor--school"}), "byo-hanthor--school")


class TestBuildActivity(unittest.TestCase):
    def test_derives_spokes_and_filters_registry(self):
        central = {"hives": [dict(REEF), dict(KUBESTELLAR)]}
        out = build_activity(central, None, "2026-12-12T00:00:00Z")
        self.assertEqual(out["generated_at"], "2026-12-12T00:00:00Z")
        self.assertEqual(out["beads"], [])
        self.assertEqual(len(out["spokes"]), 1)
        spoke = out["spokes"][0]
        self.assertEqual(spoke["spoke"], "reef")
        self.assertEqual(spoke["hiveId"], "byo-hanthor--reef")
        self.assertEqual(spoke["acmmLevel"], 5)
        self.assertEqual(spoke["governorMode"], "BUSY")
        self.assertEqual(
            spoke["agents"],
            [{"name": "scanner", "paused": False}, {"name": "reviewer", "paused": True}],
        )
        self.assertEqual([h["id"] for h in out["registry"]["hives"]], ["byo-hanthor--reef"])

    def test_local_registry_overrides_central_by_id(self):
        local_reef = dict(REEF, governorMode="IDLE")
        central = {"hives": [dict(REEF)]}
        local = {"hives": [local_reef]}
        out = build_activity(central, local, "2026-12-12T00:00:00Z")
        self.assertEqual(len(out["spokes"]), 1)
        self.assertEqual(out["spokes"][0]["governorMode"], "IDLE")

    def test_no_sources_is_honest_gap(self):
        out = build_activity(None, None, "2026-12-12T00:00:00Z")
        self.assertEqual(out["spokes"], [])
        self.assertIsNone(out["registry"])

    def test_empty_sources_still_report_registry(self):
        out = build_activity({"hives": []}, {"hives": None}, "2026-12-12T00:00:00Z")
        self.assertEqual(out["registry"], {"hives": []})


if __name__ == "__main__":
    unittest.main()
