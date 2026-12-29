"""The initialize handshake creates one connector and one store, even under concurrent hub calls."""
import os
import shutil
import tempfile
import threading
import unittest
from unittest import mock

import helpers  # noqa: F401
from traelite_persona import main as main_mod
from traelite_persona.wire import RpcError


class InitializeSingleInstanceTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(prefix="traelite-init-")
        self.addCleanup(shutil.rmtree, self.dir, True)

    def make_fakes(self, barrier=None):
        created = []
        stores = []

        class FakeStore:
            def __init__(self, path):
                stores.append(path)
                if barrier is not None:
                    try:
                        barrier.wait()
                    except threading.BrokenBarrierError:
                        pass

            def close(self):
                pass

        class FakeConnector:
            def __init__(self, store, hub, config):
                created.append(self)
                self.methods = {}
                self.channel_methods = {}

            def start(self):
                pass

            def stop(self):
                pass

        return created, stores, FakeStore, FakeConnector

    def test_concurrent_initialize_creates_one_connector(self):
        entry = threading.Barrier(2, timeout=0.2)
        start = threading.Barrier(2, timeout=2.0)
        created, stores, FakeStore, FakeConnector = self.make_fakes(entry)
        results, errors = [], []
        with mock.patch.object(main_mod, "Store", FakeStore), mock.patch.object(main_mod, "Connector", FakeConnector):
            plugin = main_mod.Plugin({"id": "traelite", "version": "0.2.2", "contributes": {}})

            def run():
                try:
                    start.wait()
                    results.append(plugin.handle("initialize", {"protocol": 1,
                                                                "extension": {"data_dir": self.dir}}))
                except Exception as exc:
                    errors.append(exc)

            threads = [threading.Thread(target=run) for _ in range(2)]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join()
        self.assertEqual(errors, [])
        self.assertEqual(len(results), 2)
        self.assertEqual(results[0], results[1])
        self.assertEqual(len(created), 1)
        self.assertEqual(len(stores), 1)

    def test_failed_initialize_can_retry_without_leaking_the_store(self):
        stores, created, fail = [], [], ["start"]

        class FakeStore:
            def __init__(self, path):
                self.closed = False
                stores.append(self)

            def close(self):
                self.closed = True

        class FakeConnector:
            def __init__(self, store, hub, config):
                created.append(self)
                self.methods = {}
                self.channel_methods = {}

            def start(self):
                if fail:
                    mode = fail.pop()
                    if mode == "start":
                        raise RuntimeError("start failed")

            def stop(self):
                pass

        with mock.patch.object(main_mod, "Store", FakeStore), mock.patch.object(main_mod, "Connector", FakeConnector):
            plugin = main_mod.Plugin({"id": "traelite", "version": "0.2.2", "contributes": {}})
            with self.assertRaises(RuntimeError):
                plugin.initialize({"protocol": 1, "extension": {"data_dir": self.dir}})
            self.assertIsNone(plugin.connector)
            self.assertIsNone(plugin.store)
            self.assertTrue(stores[0].closed)
            out = plugin.initialize({"protocol": 1, "extension": {"data_dir": self.dir}})
            self.assertEqual(out["protocol"], 1)
            self.assertIs(plugin.connector, created[-1])
            self.assertIs(plugin.store, stores[-1])
            self.assertFalse(stores[-1].closed)

        stores, created, fail = [], [], ["init"]

        class FailingConnector(FakeConnector):
            def __init__(self, store, hub, config):
                if fail:
                    fail.pop()
                    raise RuntimeError("init failed")
                super().__init__(store, hub, config)

        with mock.patch.object(main_mod, "Store", FakeStore), mock.patch.object(main_mod, "Connector", FailingConnector):
            plugin = main_mod.Plugin({"id": "traelite", "version": "0.2.2", "contributes": {}})
            before = len(stores)
            with self.assertRaises(RuntimeError):
                plugin.initialize({"protocol": 1, "extension": {"data_dir": self.dir}})
            self.assertIsNone(plugin.connector)
            self.assertTrue(stores[-1].closed)
            self.assertEqual(len(stores), before + 1)
            plugin.initialize({"protocol": 1, "extension": {"data_dir": self.dir}})
            self.assertIsNotNone(plugin.connector)
            self.assertIs(plugin.store, stores[-1])
            self.assertFalse(stores[-1].closed)

    def test_initialize_is_idempotent_and_rejects_wrong_protocol(self):
        created, stores, FakeStore, FakeConnector = self.make_fakes()
        with mock.patch.object(main_mod, "Store", FakeStore), mock.patch.object(main_mod, "Connector", FakeConnector):
            plugin = main_mod.Plugin({"id": "traelite", "version": "0.2.2", "contributes": {}})
            first = plugin.initialize({"protocol": 1, "extension": {"data_dir": self.dir}})
            second = plugin.initialize({"protocol": 1, "extension": {"data_dir": self.dir}})
            self.assertEqual(first, second)
            self.assertEqual(len(created), 1)
            self.assertEqual(len(stores), 1)
            with self.assertRaises(RpcError) as cm:
                plugin.initialize({"protocol": 2, "extension": {"data_dir": self.dir}})
            self.assertEqual(cm.exception.code, "wrong_protocol")
            self.assertEqual(len(created), 1)
            self.assertEqual(len(stores), 1)
