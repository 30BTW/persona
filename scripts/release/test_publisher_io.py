"""SSH channel failures retain both streams without a sequential-read deadlock."""
import contextlib
import io
import random
import unittest
from types import SimpleNamespace
from unittest.mock import patch

import publisher_io


class Channel:
    def __init__(self, output=b'{"phase":"confirmed"}\n', errors=b'failure\n', code=0):
        self.output, self.errors, self.code = output, errors, code
        self.closed = False

    @property
    def eof_received(self):
        return not self.output and not self.errors

    def recv_ready(self):
        # Simulate stdout waiting behind stderr's SSH window.
        return not self.errors and bool(self.output)

    def recv(self, size):
        result, self.output = self.output[:size], self.output[size:]
        return result

    def recv_stderr_ready(self):
        return bool(self.errors)

    def recv_stderr(self, size):
        result, self.errors = self.errors[:size], self.errors[size:]
        return result

    def exit_status_ready(self):
        return self.eof_received or self.closed

    def recv_exit_status(self):
        return self.code


class PublisherIOTests(unittest.TestCase):
    def collect(self, channel, timeout=10):
        stream = SimpleNamespace(channel=channel)
        return publisher_io.collect_output(stream, stream, timeout)

    def test_stderr_larger_than_window_does_not_block_stdout_or_exit(self):
        errors = b'e' * (3 * 1024 * 1024)
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            output, tail, code = self.collect(Channel(errors=errors, code=7))
        self.assertEqual(output, '{"phase":"confirmed"}\n')
        self.assertEqual(code, 7)
        self.assertEqual(tail, 'e' * publisher_io.OUTPUT_TAIL_BYTES)
        self.assertEqual(err.getvalue(), errors.decode())
        self.assertEqual(out.getvalue(), output)

    def test_missing_exit_status_fails_instead_of_accepting_a_receipt(self):
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaisesRegex(RuntimeError, 'without an exit status'):
                self.collect(Channel(code=-1))

    def test_live_streams_keep_utf8_characters_split_across_reads(self):
        for stdout, stderr in (("ready \u2603\n".encode(), "detail \U0001f680\n".encode()),
                               (b"partial \xe2\x98", b"invalid \xff")):
            with self.subTest(stdout=stdout, stderr=stderr):
                channel = Channel(output=stdout, errors=stderr)
                channel.recv_ready = lambda: bool(channel.output)
                out, err = io.StringIO(), io.StringIO()
                with patch.object(publisher_io, 'READ_BYTES', 1), contextlib.redirect_stdout(out), \
                        contextlib.redirect_stderr(err):
                    output, errors, code = self.collect(channel)
                self.assertEqual(code, 0)
                self.assertEqual(output, stdout.decode('utf-8', errors='replace'))
                self.assertEqual(errors, stderr.decode('utf-8', errors='replace'))
                self.assertEqual(out.getvalue(), output)
                self.assertEqual(err.getvalue(), errors)

    def test_lost_channel_deadline_keeps_already_received_error(self):
        channel = Channel(output=b'', errors=b'original traceback\n')
        channel.exit_status_ready = lambda: False
        out, err = io.StringIO(), io.StringIO()
        with patch.object(publisher_io.time, 'monotonic', side_effect=[0, 0, 3]), \
                patch.object(publisher_io.time, 'sleep'), \
                contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            with self.assertRaisesRegex(TimeoutError, 'original traceback'):
                self.collect(channel, timeout=2)
        self.assertEqual(err.getvalue(), 'original traceback\n')

    def test_different_channel_streams_rejected(self):
        with self.assertRaises(ValueError):
            publisher_io.collect_output(SimpleNamespace(channel=Channel()),
                                        SimpleNamespace(channel=Channel()), 10)

    def test_closed_channel_without_exit_status_fails_immediately_with_stderr_tail(self):
        channel = Channel(output=b'partial \xe2\x98', errors=b'remote crash\n')
        channel.closed = True
        channel.exit_status_ready = lambda: False
        out, err = io.StringIO(), io.StringIO()
        sleep_calls = []
        with patch.object(publisher_io.time, 'monotonic', side_effect=[0, 0, 100]), \
                patch.object(publisher_io.time, 'sleep', side_effect=sleep_calls.append), \
                contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            with self.assertRaisesRegex(RuntimeError, 'without an exit status.*remote crash'):
                self.collect(channel, timeout=60)
        self.assertEqual(sleep_calls, [])
        self.assertEqual(out.getvalue(), 'partial \ufffd')
        self.assertEqual(err.getvalue(), 'remote crash\n')

    def test_sticky_eof_ready_empty_reads_complete_without_spinning(self):
        class StickyEOFChannel(Channel):
            def __init__(self):
                super().__init__(output=b'{"phase":"confirmed"}\n', errors=b'warn\n', code=0)
                self.recv_calls = 0
                self.stderr_recv_calls = 0

            def recv_ready(self):
                return True

            def recv_stderr_ready(self):
                return True

            def recv(self, size):
                self.recv_calls += 1
                if self.recv_calls > 50:
                    raise AssertionError('busy-spun on empty stdout EOF reads')
                return super().recv(size)

            def recv_stderr(self, size):
                self.stderr_recv_calls += 1
                if self.stderr_recv_calls > 50:
                    raise AssertionError('busy-spun on empty stderr EOF reads')
                return super().recv_stderr(size)

        channel = StickyEOFChannel()
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            output, errors, code = self.collect(channel, timeout=2)
        self.assertEqual(code, 0)
        self.assertEqual(output, '{"phase":"confirmed"}\n')
        self.assertEqual(errors, 'warn\n')
        self.assertLessEqual(channel.recv_calls, 4)
        self.assertLessEqual(channel.stderr_recv_calls, 4)

    def test_sticky_eof_waiting_for_exit_status_yields_cpu_via_sleep(self):
        class StickyWaitingChannel(Channel):
            def __init__(self):
                super().__init__(output=b'', errors=b'', code=0)
                self.ready_polls = 0
                self._exit_ready = False

            def recv_ready(self):
                return True

            def recv_stderr_ready(self):
                return True

            def recv(self, size):
                self.ready_polls += 1
                if self.ready_polls > 20:
                    raise AssertionError('busy-spun without sleeping on empty EOF reads')
                return b''

            def recv_stderr(self, size):
                return b''

            def exit_status_ready(self):
                return self._exit_ready

        channel = StickyWaitingChannel()
        sleeps = []

        def fake_sleep(seconds):
            sleeps.append(seconds)
            if len(sleeps) >= 2:
                channel._exit_ready = True

        with patch.object(publisher_io.time, 'sleep', side_effect=fake_sleep), \
                contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            output, errors, code = self.collect(channel, timeout=5)
        self.assertEqual((output, errors, code), ('', '', 0))
        self.assertEqual(len(sleeps), 2)

    def test_deadline_flushes_incomplete_utf8_on_live_streams(self):
        channel = Channel(output=b'out \xe2\x98', errors=b'err \xf0\x9f')
        channel.recv_ready = lambda: bool(channel.output)
        channel.exit_status_ready = lambda: False
        out, err = io.StringIO(), io.StringIO()
        with patch.object(publisher_io.time, 'monotonic', side_effect=[0, 0, 5]), \
                patch.object(publisher_io.time, 'sleep'), \
                contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            with self.assertRaisesRegex(TimeoutError, 'exit status unconfirmed'):
                self.collect(channel, timeout=2)
        self.assertEqual(out.getvalue(), 'out \ufffd')
        self.assertEqual(err.getvalue(), 'err \ufffd')

    def test_invalid_timeout_rejected(self):
        for bad in (0, -1, -0.01, float('nan'), float('inf'), float('-inf'), True, False, '5'):
            with self.subTest(timeout=bad):
                with self.assertRaises(ValueError):
                    self.collect(Channel(), timeout=bad)

    def test_seeded_stream_draining_state_machine(self):
        for seed in range(40):
            rng = random.Random(seed)
            out_bytes = rng.choice([b'', b'ok\n', 'ready \u2603\n'.encode(), b'cut \xe2\x98'])
            err_bytes = rng.choice([b'', b'warn\n', 'boom \U0001f680\n'.encode(), b'bad \xff\xe2'])
            sticky_out = rng.choice([False, True])
            sticky_err = rng.choice([False, True])
            window_blocked = rng.choice([False, True])
            chunk_size = rng.choice([1, 2, 3, 7, 64])
            mode = rng.choice(['ok', 'nonzero', 'neg_code', 'closed_no_status', 'timeout'])
            delay_sleeps = rng.randint(0, 3)

            class SeededChannel:
                def __init__(self):
                    self.out = out_bytes
                    self.err = err_bytes
                    self.sleeps = 0
                    self.reads = 0
                    self.closed = False

                @property
                def eof_received(self):
                    return not self.out and not self.err

                def recv_ready(self):
                    if window_blocked and self.err:
                        return False
                    return bool(self.out) or (sticky_out and not self.out)

                def recv_stderr_ready(self):
                    return bool(self.err) or (sticky_err and not self.err)

                def recv(self, size):
                    self.reads += 1
                    assert self.reads < 400, f'seed={seed}: exceeded read bound'
                    n = min(size, chunk_size)
                    chunk, self.out = self.out[:n], self.out[n:]
                    return chunk

                def recv_stderr(self, size):
                    self.reads += 1
                    assert self.reads < 400, f'seed={seed}: exceeded read bound'
                    n = min(size, chunk_size)
                    chunk, self.err = self.err[:n], self.err[n:]
                    return chunk

                def exit_status_ready(self):
                    if mode in ('closed_no_status', 'timeout'):
                        return False
                    return self.eof_received and self.sleeps >= delay_sleeps

                def recv_exit_status(self):
                    if mode == 'ok':
                        return 0
                    if mode == 'nonzero':
                        return 7
                    return -1

            channel = SeededChannel()
            now = [0.0]

            def fake_monotonic():
                return now[0]

            def fake_sleep(seconds):
                channel.sleeps += 1
                assert channel.sleeps < 50, f'seed={seed}: exceeded sleep bound'
                if mode == 'closed_no_status' and channel.sleeps >= delay_sleeps:
                    channel.closed = True
                elif mode == 'timeout':
                    now[0] += 1.0
                else:
                    now[0] += seconds

            if mode == 'closed_no_status' and delay_sleeps == 0:
                channel.closed = True

            out_io, err_io = io.StringIO(), io.StringIO()
            with patch.object(publisher_io.time, 'monotonic', side_effect=fake_monotonic), \
                    patch.object(publisher_io.time, 'sleep', side_effect=fake_sleep), \
                    contextlib.redirect_stdout(out_io), contextlib.redirect_stderr(err_io):
                if mode in ('ok', 'nonzero'):
                    got_out, got_err, code = self.collect(channel, timeout=10)
                    self.assertEqual(code, 0 if mode == 'ok' else 7)
                    self.assertEqual(got_out, out_bytes.decode('utf-8', errors='replace'))
                    self.assertEqual(got_err, err_bytes.decode('utf-8', errors='replace'))
                elif mode in ('neg_code', 'closed_no_status'):
                    with self.assertRaisesRegex(RuntimeError, 'without an exit status'):
                        self.collect(channel, timeout=10)
                else:
                    with self.assertRaises(TimeoutError):
                        self.collect(channel, timeout=2)
            self.assertEqual(out_io.getvalue(), out_bytes.decode('utf-8', errors='replace'))
            self.assertEqual(err_io.getvalue(), err_bytes.decode('utf-8', errors='replace'))


if __name__ == '__main__':
    unittest.main()
