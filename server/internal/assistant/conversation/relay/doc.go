// Package relay delivers messages between conversations. It owns how a message waits for its receiver: that a queue holds
// each message once, in which order the queue and what belongs with it are saved, and what is put back when a save fails.
// It does not know what a message is about. The feature a message comes from decides its words, its identity and how long
// it is worth sending, and what that feature has saved beside the queue is carried, not read.
//
// A message enters a queue by Enqueue, Receiver.EnqueueOnce or EnqueueNoted, which differ in what a failed save leaves and in
// what is saved with it. Outbox is what a feature still has to say, saved together with the queues its messages wait in.
//
// One message of a queue goes in at a time. Pick says which, by what its feature knows of each message and by Attempts, what
// is remembered of their tries. Begin makes it the head, and Occupancy keeps it there while it is sent, without the lock.
// Then Retire takes it out, only if it still is what was sent and in one save with what its feature notes of it, or it stays
// and Attempts knows how long. Take, PutBack, Sift and Join move messages that are not being sent.
//
// The queues are Lines. Nobody outside the package can make a queue with messages in it or change a message that waits. A
// feature is shown copies of a queue and says what should happen to its messages (Discard, Rewrite, Amend, Mark, Resume,
// Vacate, Moved, Placing), and Commit is for the one caller that saves a queue together with a ledger of its own. What a message
// points to is shared with such a copy, since messages are compared by ==, and nobody changes it. The load is the exception:
// it mends what it read (Mended) before anything looks at it.
//
// Whoever is told what came of a message that leaves is told at the try that decided so, also when its removal could not be
// saved. Attempts knows a message that was told of or delivered and could not leave (Stuck), so that the next try does not
// tell it again. One that was to leave without a word is not among them. It forgets the message once it is out of the queue by
// any way: one put back, or queued again under its ID, is told of like a new one.
//
// Two operations move quiet messages, kept for a receiver without waking it, into its queue, and they fail differently:
//
//   - Wake, when their time comes. Where quiet messages have rows of their own, the queue is saved first and the rows go
//     after that, so a manager that stops in between repeats a message and never loses one. The next Wake finds the message
//     in the queue and only finishes: a second copy under the same ID could not be told from the first when it leaves.
//   - Release, when the owner asks for them now. The queue, the rows and their wakes change in one transaction or not at all.
//
// Attempts and Occupancy hold what they say. The queues and the lock over all of it still lie in the assistant root, which
// lends them through Book (#43445). They come here last; archguard's TestRelayStateAccess lists who still touches them, and
// which step takes each one away.
//
//persona:layer application
package relay
