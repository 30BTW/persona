"""Drain both SSH streams without losing a remote failure behind a full window."""
import codecs
import math
import sys
import time

OUTPUT_TAIL_BYTES = 1024 * 1024
READ_BYTES = 64 * 1024
KEEPALIVE_SECONDS = 30


def _flush_streams(streams):
    for _, _, _, stream, decode in streams:
        final = decode.decode(b'', final=True)
        if final:
            stream.write(final)
            stream.flush()


def collect_output(stdout, stderr, timeout):
    if (isinstance(timeout, bool) or not isinstance(timeout, (int, float))
            or not math.isfinite(timeout) or timeout <= 0):
        raise ValueError('Publisher SSH timeout must be a positive finite number')
    channel = stdout.channel
    if stderr.channel is not channel:
        raise ValueError('Publisher streams must share one SSH channel')
    deadline = time.monotonic() + timeout
    output, errors = bytearray(), bytearray()
    decoder = codecs.getincrementaldecoder('utf-8')
    streams = (
        (channel.recv_ready, channel.recv, output, sys.stdout, decoder(errors='replace')),
        (channel.recv_stderr_ready, channel.recv_stderr, errors, sys.stderr, decoder(errors='replace')),
    )
    while True:
        saw_empty = [False] * len(streams)
        for idx, (ready, receive, tail, stream, decode) in enumerate(streams):
            if ready():
                data = receive(READ_BYTES)
                if data:
                    tail.extend(data)
                    del tail[:-OUTPUT_TAIL_BYTES]
                    text = decode.decode(data)
                    if text:
                        stream.write(text)
                        stream.flush()
                else:
                    saw_empty[idx] = True
        drained = all(
            saw_empty[idx] or not ready()
            for idx, (ready, _, _, _, _) in enumerate(streams)
        )
        if drained and (channel.eof_received or channel.closed):
            if channel.exit_status_ready():
                _flush_streams(streams)
                code = channel.recv_exit_status()
                if code < 0:
                    raise RuntimeError(
                        'Publisher SSH channel closed without an exit status; '
                        f'stderr tail: {errors[-2000:].decode("utf-8", errors="replace")}'
                    )
                return output.decode('utf-8', errors='replace'), errors.decode('utf-8', errors='replace'), code
            if channel.closed:
                _flush_streams(streams)
                raise RuntimeError(
                    'Publisher SSH channel closed without an exit status; '
                    f'stderr tail: {errors[-2000:].decode("utf-8", errors="replace")}'
                )
        if time.monotonic() >= deadline:
            _flush_streams(streams)
            raise TimeoutError('Publisher SSH output deadline exceeded; exit status unconfirmed; '
                               f'stderr tail: {errors[-2000:].decode("utf-8", errors="replace")}')
        if drained:
            time.sleep(0.01)
