import SwiftUI

/// Recording metadata section for read-only hub recordings opened in Knowledge (`GET /api/v1/kb/recordings/{id}`),
/// displaying the recording device (mapping `meta.device == "lark"` to Feishu meeting bot), start time, and duration.
struct KBRecordingMetaSection: View {
    var meta: KBRecordingMeta

    var body: some View {
        if meta.deviceLabel != nil || meta.startedAt != nil || meta.durationSeconds != nil {
            Section {
                if let deviceLabel = meta.deviceLabel {
                    LabeledContent(String(localized: "Recorded by [Recording Meta]")) {
                        Text(deviceLabel)
                            .lineLimit(1)
                            .accessibilityIdentifier("kb-recording-device")
                    }
                }
                if let startedAt = meta.startedAt {
                    LabeledContent(String(localized: "Started")) {
                        Text(ItemFacts.format(startedAt)).monospacedDigit().lineLimit(1)
                    }
                }
                if let duration = meta.durationSeconds, duration > 0 {
                    LabeledContent(String(localized: "Duration [Recording Meta]")) {
                        Text(RecordingFormat.clock(duration)).monospacedDigit().lineLimit(1)
                    }
                }
            }
        }
    }
}

/// Read-only transcript section for hub recordings opened in Knowledge, supporting timestamp jumps from the minutes.
struct KBRecordingTranscriptSection: View {
    var sentences: [RecordingSentence]
    var lit: Int?

    var body: some View {
        if !sentences.isEmpty {
            let ids = RecordingDetailView.stableIDs(sentences)
            Section("Transcript") {
                ForEach(Array(sentences.enumerated()), id: \.offset) { index, sentence in
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        Text(RecordingFormat.clock(sentence.start))
                            .font(Theme.Font.caption.monospacedDigit())
                            .foregroundStyle(.secondary)
                        Text(sentence.text)
                            .readingContent()
                            .font(Theme.Font.body)
                            .textSelection(.enabled)
                    }
                    .id(ids[index])
                    .listRowBackground(lit == index ? Theme.accentTint : nil)
                    .accessibilityIdentifier(lit == index ? "kb-recording-sentence-lit" : "kb-recording-sentence")
                }
            }
        }
    }
}
