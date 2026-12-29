import Foundation
import PersonaWire
import Testing

@MainActor
struct MemoryDreamProposalsWireTests {
    private static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()

    private static func fixture(_ name: String) throws -> [String: Any] {
        let url = repoRoot.appending(path: "spec/fixtures/memory-dream-proposals/\(name)")
        let data = try Data(contentsOf: url)
        return try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    private static func cases(_ name: String) throws -> [[String: Any]] {
        let root = try fixture(name)
        return try #require(root["cases"] as? [[String: Any]])
    }

    private static func data(for value: Any) throws -> Data {
        try JSONSerialization.data(withJSONObject: value, options: [.sortedKeys, .withoutEscapingSlashes])
    }

    @Test func decodesProposalFixturesAndRoundTrips() throws {
        let cases = try Self.cases("proposals.json")
        #expect(cases.count >= 4)

        let first = try #require(cases[0]["expected"] as? [String: Any])
        #expect(first["definition"] as? String == "MemoryDreamProposalsResponse")
        let responseValue = try #require(first["value"])
        let responseData = try Self.data(for: responseValue)
        let response = try JSONDecoder().decode(MemoryDreamProposalsResponse.self, from: responseData)
        #expect(response.proposals.count == 2)
        #expect(response.regressionCount == 3)
        #expect(response.proposals[0].id == MemoryDreamProposalID("prop-entity-01"))
        #expect(response.proposals[0].scope == .entityStyle)
        #expect(response.proposals[0].status == .pending)
        #expect(response.proposals[0].entityKey == "chats:lark-f_team")
        #expect(response.proposals[0].entityLabel == "Release Chat")
        #expect(response.proposals[0].entityKind == .chats)
        #expect(response.proposals[0].lang == .en)
        #expect(response.proposals[0].pairs.count == 2)
        #expect(response.proposals[0].sentIDs == [101, 102])
        #expect(response.proposals[0].sources?.first?.href == "/persona/sample?machine=server&manager=personal")
        #expect(response.proposals[1].scope == .globalBoundary)
        #expect(response.proposals[1].boundaryPattern == .unpromptedCommitment)
        #expect(response.proposals[1].entityKind == .global)

        let encoded = try JSONEncoder().encode(response)
        let roundTrip = try JSONDecoder().decode(MemoryDreamProposalsResponse.self, from: encoded)
        #expect(roundTrip == response)

        let second = try #require(cases[1]["expected"] as? [String: Any])
        #expect(second["definition"] as? String == "MemoryDreamProposalDecisionResponse")
        let decisionValue = try #require(second["value"])
        let decision = try JSONDecoder().decode(
            MemoryDreamProposalDecisionResponse.self,
            from: try Self.data(for: decisionValue)
        )
        #expect(decision.proposal.status == .approved)
        #expect(decision.proposal.decidedAt == "2026-01-02T12:30:00Z")
        #expect(decision.proposal.appliedRunID?.rawValue == "1767355200000-0123456789abcdef")
        #expect(decision.appliedRun?.id.rawValue == "1767355200000-0123456789abcdef")
        #expect(decision.appliedRun?.kind == .communicationStyle)
        #expect(decision.appliedRun?.state == .changed)
        #expect(decision.appliedRun?.change?.undo == .available)
        let decisionRoundTrip = try JSONDecoder().decode(
            MemoryDreamProposalDecisionResponse.self,
            from: JSONEncoder().encode(decision)
        )
        #expect(decisionRoundTrip == decision)

        let third = try #require(cases[2]["expected"] as? [String: Any])
        #expect(third["definition"] as? String == "MemoryDreamRegressionCase")
        let regressionValue = try #require(third["value"])
        let regressionCase = try JSONDecoder().decode(
            MemoryDreamRegressionCase.self,
            from: try Self.data(for: regressionValue)
        )
        #expect(regressionCase.id == MemoryDreamRegressionID("reg-01"))
        #expect(regressionCase.originKind == .inboxAgent)
        #expect(regressionCase.editReason == .factError)
        #expect(regressionCase.hardBlockCodes == ["POLARITY_FLIP"])
        #expect(regressionCase.beforeMasked == (regressionValue as? [String: Any])?["before_masked"] as? String)
        let regressionRoundTrip = try JSONDecoder().decode(
            MemoryDreamRegressionCase.self,
            from: JSONEncoder().encode(regressionCase)
        )
        #expect(regressionRoundTrip == regressionCase)

        let fourth = try #require(cases[3]["expected"] as? [String: Any])
        #expect(fourth["definition"] as? String == "MemoryDreamDiffClass")
        let diffRaw = try #require(fourth["value"] as? String)
        let diff = try JSONDecoder().decode(MemoryDreamDiffClass.self, from: Data("\"\(diffRaw)\"".utf8))
        #expect(diff == .factOrPolarityFix)
    }

    @Test func decodesEvidenceFixtures() throws {
        let cases = try Self.cases("evidence.json")
        #expect(cases.count >= 7)
        var seenEvidence: Set<MemoryDreamPreferenceEvidenceStatus> = []
        var seenGate: Set<MemoryDreamRegressionGateStatus> = []

        for c in cases {
            let expected = try #require(c["expected"] as? [String: Any])
            let definition = try #require(expected["definition"] as? String)
            let value = try #require(expected["value"])
            let raw = try Self.data(for: value)
            switch definition {
            case "MemoryDreamPreferenceEvidenceSummary":
                let evidence = try JSONDecoder().decode(MemoryDreamPreferenceEvidenceSummary.self, from: raw)
                seenEvidence.insert(evidence.status)
                if evidence.status == .verified {
                    #expect(evidence.runID?.rawValue == "1767355200000-0123456789abcdef")
                    #expect(evidence.sourceMessageCount == 2)
                } else {
                    #expect(evidence.runID == nil)
                    #expect(evidence.sourceMessageCount == 0)
                }
                let roundTrip = try JSONDecoder().decode(
                    MemoryDreamPreferenceEvidenceSummary.self,
                    from: JSONEncoder().encode(evidence)
                )
                #expect(roundTrip == evidence)
            case "MemoryDreamRegressionSummary":
                let summary = try JSONDecoder().decode(MemoryDreamRegressionSummary.self, from: raw)
                seenGate.insert(summary.status)
                #expect(summary.pass >= 0)
                #expect(summary.requiredExecutable >= summary.pass)
                let roundTrip = try JSONDecoder().decode(
                    MemoryDreamRegressionSummary.self,
                    from: JSONEncoder().encode(summary)
                )
                #expect(roundTrip == summary)
            default:
                Issue.record("unexpected fixture definition \(definition)")
            }
        }
        #expect(seenEvidence == Set(MemoryDreamPreferenceEvidenceStatus.all))
        #expect(seenGate == Set(MemoryDreamRegressionGateStatus.all))
    }

    @Test func unknownEnumsKeepRawValueAndEncodeBack() throws {
        let raw = """
        {
          "proposals": [
            {
              "id": "prop-future",
              "scope": "future_scope",
              "status": "future_status",
              "entity_key": "chats:x",
              "entity_label": "Future",
              "entity_kind": "future_kind",
              "lang": "fr",
              "boundary_pattern": "future_boundary",
              "after": "new",
              "pairs": [{"before": "old", "after": "new"}],
              "summary": "summary",
              "created_at": "2026-01-02T12:00:00Z",
              "regression": {
                "status": "future_gate",
                "pass": 1,
                "fail": 2,
                "unverified": 3,
                "executable": 4,
                "hard_block": 5,
                "required_executable": 6
              },
              "extra_field": {"ignored": true}
            }
          ],
          "regression_count": 1,
          "preference_evidence": {
            "status": "future_evidence",
            "source_message_count": 4
          },
          "unknown_root_field": "ignored"
        }
        """
        let response = try JSONDecoder().decode(MemoryDreamProposalsResponse.self, from: Data(raw.utf8))
        #expect(response.proposals.count == 1)
        let proposal = try #require(response.proposals.first)
        #expect(proposal.id == MemoryDreamProposalID("prop-future"))
        #expect(proposal.scope == .unknown("future_scope"))
        #expect(proposal.status == .unknown("future_status"))
        #expect(proposal.entityKind == .unknown("future_kind"))
        #expect(proposal.lang == .unknown("fr"))
        #expect(proposal.boundaryPattern == .unknown("future_boundary"))
        #expect(proposal.regression?.status == .unknown("future_gate"))
        #expect(response.preferenceEvidence?.status == .unknown("future_evidence"))
        #expect(response.preferenceEvidence?.sourceMessageCount == 4)

        let encoded = try JSONEncoder().encode(response)
        let decodedAgain = try JSONDecoder().decode(MemoryDreamProposalsResponse.self, from: encoded)
        #expect(decodedAgain == response)
        let object = try #require(JSONSerialization.jsonObject(with: encoded) as? [String: Any])
        let encodedProposal = try #require((object["proposals"] as? [[String: Any]])?.first)
        #expect(encodedProposal["scope"] as? String == "future_scope")
        #expect(encodedProposal["status"] as? String == "future_status")
        #expect(encodedProposal["lang"] as? String == "fr")
        #expect(encodedProposal["boundary_pattern"] as? String == "future_boundary")
    }

    @Test func regressionOriginUnknownLiteralMapsToKnownValueAndOthersStayUnknown() throws {
        let literalUnknown = try JSONDecoder().decode(
            MemoryDreamRegressionOriginKind.self,
            from: Data(#""unknown""#.utf8)
        )
        #expect(literalUnknown == .unknownValue)
        #expect(literalUnknown.rawValue == "unknown")
        #expect(try JSONEncoder().encode(literalUnknown) == Data(#""unknown""#.utf8))

        let future = try JSONDecoder().decode(
            MemoryDreamRegressionOriginKind.self,
            from: Data(#""future_origin""#.utf8)
        )
        #expect(future == .unknown("future_origin"))
        #expect(future.rawValue == "future_origin")
        #expect(try JSONEncoder().encode(future) == Data(#""future_origin""#.utf8))
    }

    @Test func missingOptionalFieldsAndMalformedNestedValuesDoNotCrash() throws {
        let raw = """
        {
          "proposals": [
            {
              "id": "prop-min",
              "scope": "entity_style",
              "status": "pending",
              "entity_key": "people:1",
              "entity_label": "Person",
              "entity_kind": "people",
              "lang": "zh",
              "after": "after",
              "summary": "summary",
              "created_at": "2026-01-02T12:00:00Z",
              "sources": "not-an-array",
              "sent_ids": ["not-a-number"],
              "pairs": [{"before": "only"}],
              "regression": {"status": "stale", "pass": "bad"}
            }
          ]
        }
        """
        let response = try JSONDecoder().decode(MemoryDreamProposalsResponse.self, from: Data(raw.utf8))
        #expect(response.regressionCount == 0)
        #expect(response.preferenceEvidence == nil)
        let proposal = try #require(response.proposals.first)
        #expect(proposal.before == nil)
        #expect(proposal.sources == nil)
        #expect(proposal.sentIDs == nil)
        #expect(proposal.pairs == [MemoryDreamFewShotPair(before: "only", after: "")])
        #expect(proposal.regression?.status == .stale)
        #expect(proposal.regression?.pass == 0)
        #expect(proposal.regression?.requiredExecutable == 0)
    }

    @Test func everyKnownEnumValueRoundTrips() throws {
        let enums: [[String]] = [
            MemoryDreamDiffClass.all.map(\.rawValue),
            MemoryDreamProposalScope.all.map(\.rawValue),
            MemoryDreamProposalStatus.all.map(\.rawValue),
            MemoryDreamProposalEntityKind.all.map(\.rawValue),
            MemoryDreamProposalLang.all.map(\.rawValue),
            MemoryDreamBoundaryPattern.all.map(\.rawValue),
            MemoryDreamRegressionOriginKind.all.map(\.rawValue),
            MemoryDreamRegressionEditReason.all.map(\.rawValue),
            MemoryDreamPreferenceEvidenceStatus.all.map(\.rawValue),
            MemoryDreamRegressionGateStatus.all.map(\.rawValue)
        ]
        #expect(enums.allSatisfy { !$0.isEmpty })

        for raw in MemoryDreamDiffClass.all.map(\.rawValue) {
            let value = try JSONDecoder().decode(MemoryDreamDiffClass.self, from: Data("\"\(raw)\"".utf8))
            #expect(value.rawValue == raw)
            #expect(try JSONDecoder().decode(MemoryDreamDiffClass.self, from: JSONEncoder().encode(value)) == value)
        }
        for raw in MemoryDreamProposalScope.all.map(\.rawValue) {
            let value = try JSONDecoder().decode(MemoryDreamProposalScope.self, from: Data("\"\(raw)\"".utf8))
            #expect(value.rawValue == raw)
            #expect(try JSONDecoder().decode(MemoryDreamProposalScope.self, from: JSONEncoder().encode(value)) == value)
        }
        for raw in MemoryDreamProposalStatus.all.map(\.rawValue) {
            let value = try JSONDecoder().decode(MemoryDreamProposalStatus.self, from: Data("\"\(raw)\"".utf8))
            #expect(value.rawValue == raw)
            #expect(try JSONDecoder().decode(MemoryDreamProposalStatus.self, from: JSONEncoder().encode(value)) == value)
        }
        for raw in MemoryDreamProposalEntityKind.all.map(\.rawValue) {
            let value = try JSONDecoder().decode(MemoryDreamProposalEntityKind.self, from: Data("\"\(raw)\"".utf8))
            #expect(value.rawValue == raw)
            #expect(try JSONDecoder().decode(MemoryDreamProposalEntityKind.self, from: JSONEncoder().encode(value)) == value)
        }
        for raw in MemoryDreamProposalLang.all.map(\.rawValue) {
            let value = try JSONDecoder().decode(MemoryDreamProposalLang.self, from: Data("\"\(raw)\"".utf8))
            #expect(value.rawValue == raw)
            #expect(try JSONDecoder().decode(MemoryDreamProposalLang.self, from: JSONEncoder().encode(value)) == value)
        }
        for raw in MemoryDreamBoundaryPattern.all.map(\.rawValue) {
            let value = try JSONDecoder().decode(MemoryDreamBoundaryPattern.self, from: Data("\"\(raw)\"".utf8))
            #expect(value.rawValue == raw)
            #expect(try JSONDecoder().decode(MemoryDreamBoundaryPattern.self, from: JSONEncoder().encode(value)) == value)
        }
        for raw in MemoryDreamRegressionOriginKind.all.map(\.rawValue) {
            let value = try JSONDecoder().decode(MemoryDreamRegressionOriginKind.self, from: Data("\"\(raw)\"".utf8))
            #expect(value.rawValue == raw)
            #expect(try JSONDecoder().decode(MemoryDreamRegressionOriginKind.self, from: JSONEncoder().encode(value)) == value)
        }
        for raw in MemoryDreamRegressionEditReason.all.map(\.rawValue) {
            let value = try JSONDecoder().decode(MemoryDreamRegressionEditReason.self, from: Data("\"\(raw)\"".utf8))
            #expect(value.rawValue == raw)
            #expect(try JSONDecoder().decode(MemoryDreamRegressionEditReason.self, from: JSONEncoder().encode(value)) == value)
        }
        for raw in MemoryDreamPreferenceEvidenceStatus.all.map(\.rawValue) {
            let value = try JSONDecoder().decode(MemoryDreamPreferenceEvidenceStatus.self, from: Data("\"\(raw)\"".utf8))
            #expect(value.rawValue == raw)
            #expect(try JSONDecoder().decode(MemoryDreamPreferenceEvidenceStatus.self, from: JSONEncoder().encode(value)) == value)
        }
        for raw in MemoryDreamRegressionGateStatus.all.map(\.rawValue) {
            let value = try JSONDecoder().decode(MemoryDreamRegressionGateStatus.self, from: Data("\"\(raw)\"".utf8))
            #expect(value.rawValue == raw)
            #expect(try JSONDecoder().decode(MemoryDreamRegressionGateStatus.self, from: JSONEncoder().encode(value)) == value)
        }
    }
}
