package node

import (
	"context"
	"io"
)

// readUntilDone is r until ctx ends: from then on a Read fails with ctx's cause at once, also the one that was
// waiting. release drops the watch on ctx once the reader is no longer used.
//
// `personad node --stdio` reads the hub from stdin, and the pipe or socket sshd hands it is a blocking descriptor:
// Close does not interrupt a read on it and it takes no deadline. A node told to stop (SIGTERM cancels ctx) stayed in
// that read, so Serve never returned, its cleanup never ran, and it went on answering the hub until it was killed
// (#23087). With this the read loop sees the connection end as it does at EOF. The goroutine reading r is left in its
// read, since nothing can end it, and drops what that read returns: the process exits right after Serve.
func readUntilDone(ctx context.Context, r io.Reader) (_ io.Reader, release func() bool) {
	pr, pw := io.Pipe()
	go func() {
		_, err := io.Copy(pw, r)
		_ = pw.CloseWithError(err) // nil is io.EOF to the reader: the hub went away
	}()
	// The write half is what gives the reader an error of its own; the first one stays (io.PipeWriter.CloseWithError).
	return pr, context.AfterFunc(ctx, func() { _ = pw.CloseWithError(context.Cause(ctx)) })
}
