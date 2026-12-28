"""A late Set-Cookie from a client replaced by logout or re-login must not overwrite the current session."""
import threading

from helpers import Case, mock_server

COOKIE_TWO = "sessionid=demo-session-0002; uid_tt=demo-uid-0002; passport_csrf_token=demo-csrf-0002"
LIST_V35 = "/api/bff/conversation/list_v35"


def set_cookie_fault(mock, value="sessionid=stale-session-9999; Path=/"):
    mock.faults.append((LIST_V35, {"status": 200, "body": {"code": 0, "data": {}},
                                   "headers": {"Set-Cookie": value}}))


class SessionRenewalFenceTest(Case):
    def test_late_renewal_from_replaced_client_does_not_overwrite_new_account(self):
        self.assertTrue(self.login()["done"])
        account_one = self.conn.account
        old_client = self.conn.syncer.client
        self.mock.cookies.add(COOKIE_TWO)
        out = self.conn.login_step({"step": "cookie", "values": {"cookie": COOKIE_TWO, "account": ""}})
        self.assertTrue(out.get("done"), out)
        account_two = self.conn.account
        self.assertNotEqual(account_one, account_two)
        self.assertEqual(self.hub.saved()["account_id"], account_two)
        self.assertEqual(self.hub.saved()["cookie"], COOKIE_TWO)

        # A response from the replaced client completes after the switch and carries a Set-Cookie.
        set_cookie_fault(self.mock)
        old_client.probe()
        self.assertEqual(self.conn.session["cookie"], COOKIE_TWO)
        self.assertEqual(self.hub.saved()["cookie"], COOKIE_TWO)
        self.assertEqual(self.hub.saved()["account_id"], account_two)
        self.assertEqual(self.conn.syncer.client.cookie_header(), COOKIE_TWO)

    def test_current_client_renewal_is_saved_and_logout_fences_the_old_client(self):
        self.assertTrue(self.login()["done"])
        client = self.conn.syncer.client
        rotated = "sessionid=rotated-session-0002; uid_tt=demo-uid-0001; passport_csrf_token=demo-csrf-0001"
        self.mock.cookies.add(rotated)
        set_cookie_fault(self.mock, "sessionid=rotated-session-0002; Path=/")
        client.probe()
        self.assertEqual(self.hub.saved()["cookie"], rotated)
        self.assertIn("rotated-session-0002", client.cookie_header())

        self.conn.logout({})
        self.assertIsNone(self.hub.secret)
        self.assertIsNone(self.conn.session)
        set_cookie_fault(self.mock, "sessionid=after-logout-9999; Path=/")
        client.probe()
        self.assertIsNone(self.hub.secret)
        self.assertIsNone(self.conn.session)

    def test_complete_login_save_and_swap_are_atomic_against_stale_renewal(self):
        self.assertTrue(self.login()["done"])
        old_client = self.conn.syncer.client
        self.mock.cookies.add(COOKIE_TWO)
        saved = threading.Event()
        release = threading.Event()
        original_call = self.hub.call
        blocked = [False]

        def blocking_call(method, params):
            result = original_call(method, params)
            if method == "connector.secrets.save" and not blocked[0]:
                blocked[0] = True
                saved.set()
                release.wait(5)
            return result

        self.hub.call = blocking_call
        errors = []

        def login_second():
            try:
                out = self.conn.login_step({"step": "cookie", "values": {"cookie": COOKIE_TWO, "account": ""}})
                if not out.get("done"):
                    errors.append(out)
            except Exception as exc:
                errors.append(exc)

        login_thread = threading.Thread(target=login_second)
        login_thread.start()
        try:
            self.assertTrue(saved.wait(5))
            set_cookie_fault(self.mock)
            renew_thread = threading.Thread(target=old_client.probe)
            renew_thread.start()
            release.set()
            renew_thread.join(5)
            login_thread.join(5)
            self.assertFalse(renew_thread.is_alive())
            self.assertFalse(login_thread.is_alive())
        finally:
            release.set()
            self.hub.call = original_call
        self.assertEqual(errors, [])
        self.assertEqual(self.hub.saved()["cookie"], COOKIE_TWO)
        self.assertEqual(self.conn.session["cookie"], COOKIE_TWO)

    def test_restore_does_not_overwrite_a_concurrent_login(self):
        self.assertTrue(self.login()["done"])
        account_one = self.conn.account
        self.mock.cookies.add(COOKIE_TWO)
        self.conn.session = None
        self.conn.syncer = None
        self.conn._running = True
        loaded = threading.Event()
        release = threading.Event()
        original_load = self.conn._load_secret

        def slow_load():
            result = original_load()
            loaded.set()
            release.wait(5)
            return result

        self.conn._load_secret = slow_load
        restore_thread = threading.Thread(target=self.conn._restore)
        restore_thread.start()
        login_thread = None
        try:
            self.assertTrue(loaded.wait(5))
            login_client_seen = threading.Event()
            login_done = threading.Event()
            original_make = self.conn.make_client

            def tracking_make(base_url, cookie, **kw):
                if cookie == COOKIE_TWO:
                    login_client_seen.set()
                return original_make(base_url, cookie, **kw)

            self.conn.make_client = tracking_make
            login_errors = []

            def login_second():
                try:
                    out = self.conn.login_step({"step": "cookie", "values": {"cookie": COOKIE_TWO, "account": ""}})
                    if not out.get("done"):
                        login_errors.append(out)
                except Exception as exc:
                    login_errors.append(exc)
                finally:
                    login_done.set()

            login_thread = threading.Thread(target=login_second)
            login_thread.start()
            try:
                login_client_seen.wait(1.0)
                login_done.wait(1.0)
                release.set()
                login_thread.join(5)
                restore_thread.join(5)
            finally:
                release.set()
                self.conn.make_client = original_make
        finally:
            release.set()
            self.conn._load_secret = original_load
        self.assertEqual(login_errors, [])
        self.assertFalse(login_thread.is_alive())
        self.assertFalse(restore_thread.is_alive())
        self.assertNotEqual(account_one, self.conn.account)
        self.assertEqual(self.hub.saved()["cookie"], COOKIE_TWO)
        self.assertEqual(self.conn.session["cookie"], COOKIE_TWO)
