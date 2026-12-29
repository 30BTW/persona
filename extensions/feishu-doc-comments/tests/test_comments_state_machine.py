from collections import Counter
import json
from pathlib import Path
import random
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))
import comments


DOC_URL = "https://open.feishu.cn/docx/doc1"
SEEDS = 16
TAIL_STEPS = 25

ALLOWED_TRANSITIONS = {
    "queued": {"queued", "accepted", "failed", "draft", "skipped", "stale", "expired"},
    "accepted": {"accepted", "draft", "failed", "skipped", "stale", "expired"},
    "draft": {"draft", "stale", "expired", "reserved", "sent"},
    "reserved": {"reserved", "sent"},
    "sent": {"sent"},
    "observed": {"observed"},
    "historical": {"historical"},
    "stale": {"stale"},
    "failed": {"failed"},
    "expired": {"expired"},
    "skipped": {"skipped"},
}


def reply(author="guest", rid="1", text="hello", mention=True):
    elements = []
    if text is not None:
        elements.append({"text_run": {"text": text}})
    if mention:
        elements.append({"person": {"user_id": "owner"}})
    return {"user_id": author, "reply_id": rid, "create_time": rid, "content": {"elements": elements}}


class FakeClock:
    def __init__(self):
        self.now = 1_700_000_000.0

    def time(self):
        return self.now


class FakeFeishu:
    def __init__(self):
        self.comments = {}
        self.posts = []

    def identity(self):
        return "owner"

    def api(self, path, params, data=None):
        if data is not None:
            self.posts.append((path, data))
            return {"reply_id": "posted-" + str(len(self.posts))}
        prefix = "drive/v1/files/doc1/comments"
        if path == prefix:
            items = []
            for cid in sorted(self.comments):
                item = self.comments[cid]
                if item["is_solved"]:
                    continue
                items.append({"comment_id": item["comment_id"], "is_solved": item["is_solved"],
                              "quote": item["quote"], "is_whole": item["is_whole"]})
            return {"items": items, "has_more": False}
        if path.startswith(prefix + "/") and path.endswith("/replies"):
            cid = path[len(prefix) + 1:-len("/replies")]
            item = self.comments.get(cid)
            return {"items": list(item["replies"]) if item else [], "has_more": False}
        raise AssertionError(path)


class StateMachineProperties(unittest.TestCase):
    def snapshot(self, monitor):
        return {row[0]: {"state": row[1], "answer": row[2], "code": row[3], "scope": row[4]}
                for row in monitor.db.execute("SELECT id, state, answer, code, scope FROM job")}

    def run_seed(self, seed):
        rng = random.Random(seed)
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        path = Path(folder.name)
        clock = FakeClock()
        original_time = comments.time
        comments.time = clock
        self.addCleanup(setattr, comments, "time", original_time)
        fake = FakeFeishu()
        lark = comments.Lark("")
        lark.api = fake.api
        lark.identity = fake.identity
        frames = []
        runtime = comments.Runtime()
        runtime.write = frames.append
        config = {"documents": [DOC_URL], "authors": ["guest"], "trigger": "mention",
                  "skip_history": False, "mode": "auto" if seed % 2 == 0 else "confirm"}
        monitor = comments.Monitor(path, config, runtime.receive)
        self.addCleanup(monitor.db.close)
        monitor.api = lark
        runtime.monitor = monitor
        coverage = Counter()
        states = set()
        posted_jobs = set()
        answer_counter = [0]

        def check_transitions(before):
            after = self.snapshot(monitor)
            for job_id, row in after.items():
                if job_id not in before:
                    self.assertIn(row["state"], {"queued", "observed", "historical"})
                    coverage[(None, row["state"])] += 1
                    continue
                old = before[job_id]["state"]
                new = row["state"]
                if old != new:
                    self.assertIn(new, ALLOWED_TRANSITIONS[old], "%s -> %s" % (old, new))
                    coverage[(old, new)] += 1
                if new in ("reserved", "sent"):
                    self.assertEqual(row["answer"], "")
                    self.assertEqual(row["code"], "")
            for job_id in before:
                self.assertIn(job_id, after)
            states.update(row["state"] for row in after.values())
            return after

        def check_drafts(after):
            file = path / "drafts.json"
            self.assertTrue(file.is_file())
            drafts = json.loads(file.read_text(encoding="utf-8"))
            self.assertIsInstance(drafts, list)
            by_code = {row["code"]: row for row in after.values() if row["state"] == "draft"}
            for entry in drafts:
                self.assertEqual(set(entry), {"document", "thread", "quote", "comment", "reply", "approval"})
                self.assertIn(entry["approval"], by_code)
                self.assertEqual(entry["reply"], by_code[entry["approval"]]["answer"])
                coverage["drafts_entries"] += 1

        def tick():
            before = self.snapshot(monitor)
            draft_jobs = {job_id: row for job_id, row in before.items() if row["state"] == "draft"}
            posts_before = len(fake.posts)
            result = monitor.tick()
            coverage["ticks"] += 1
            self.assertIn(result, ("connected", "error", "not_connected"))
            after = check_transitions(before)
            check_drafts(after)
            for _, data in fake.posts[posts_before:]:
                text = data["content"]["elements"][0]["text_run"]["text"]
                matches = [job_id for job_id, row in draft_jobs.items() if row["answer"] == text]
                self.assertEqual(len(matches), 1)
                job_id = matches[0]
                self.assertNotIn(job_id, posted_jobs)
                posted_jobs.add(job_id)
                self.assertIn(after[job_id]["state"], ("reserved", "sent"))
                coverage["posts"] += 1
            return result

        def drain(fail_probability=0.0):
            accepted = []
            while frames:
                frame = frames.pop(0)
                before = self.snapshot(monitor)
                if rng.random() < fail_probability:
                    runtime.receipt({"id": frame["id"], "error": {"code": "failed"}})
                    coverage["receipt_failed"] += 1
                else:
                    runtime.receipt({"id": frame["id"], "result": {}})
                    accepted.append(frame["params"]["message"])
                    coverage["receipt_accepted"] += 1
                check_transitions(before)
            return accepted

        def answer(message, text):
            before = self.snapshot(monitor)
            ref = "ref-" + message["id"][:8]
            result = runtime.handle("channel.send", {"contribution": comments.CHANNEL, "ref": ref,
                                                      "reply_to": message["id"], "kind": "answer",
                                                      "text": text})
            self.assertEqual(result, {"message_id": ref})
            after = check_transitions(before)
            state = after[message["id"]]["state"]
            coverage["answers"] += 1
            coverage["answer_" + state] += 1
            return state

        def add_thread(cid, rid, author="guest", text="hello", mention=True, quote="quote", whole=False):
            fake.comments[cid] = {"comment_id": cid, "is_solved": False, "quote": quote,
                                  "is_whole": whole, "replies": [reply(author, rid, text, mention)]}

        def add_reply(cid, rid, author="guest", text="hello", mention=True):
            fake.comments[cid]["replies"].append(reply(author, rid, text, mention))

        # Deterministic prefix that visits every documented job state.
        add_thread("1", "1", text="中文评论")
        tick()
        accepted = drain()
        self.assertEqual(len(accepted), 1)
        self.assertEqual(answer(accepted[0], json.dumps({"reply": "已收到"}, ensure_ascii=False)), "draft")
        if config["mode"] == "confirm":
            tick()
            draft = json.loads((path / "drafts.json").read_text(encoding="utf-8"))[0]
            config["approval"] = draft["approval"]
        tick()
        self.assertEqual(len(fake.posts), 1)

        add_thread("2", "10", text="稍后处理")
        tick()
        self.assertEqual(len(frames), 1)
        clock.now += comments.TTL + 1
        tick()
        self.assertEqual(len(drain()), 1)

        config["mode"] = "observe"
        monitor.mode = "observe"
        add_thread("3", "20", text="观察")
        tick()
        self.assertEqual(frames, [])

        config["mode"] = "auto"
        monitor.mode = "auto"
        add_reply("1", "2", text="新回复")
        tick()
        accepted = drain()
        self.assertEqual(len(accepted), 1)
        self.assertEqual(answer(accepted[0], json.dumps({"reply": "回复新评论"}, ensure_ascii=False)), "draft")
        fake.comments["1"]["quote"] = "changed"
        tick()

        add_thread("4", "30", text="坏答案")
        tick()
        accepted = drain()
        self.assertEqual(len(accepted), 1)
        self.assertEqual(answer(accepted[0], "not json"), "failed")

        add_thread("5", "40", text="空答案")
        tick()
        accepted = drain()
        self.assertEqual(len(accepted), 1)
        self.assertEqual(answer(accepted[0], '{"reply":"  "}'), "skipped")
        prefix_transitions = sum(value for key, value in coverage.items() if isinstance(key, tuple))
        prefix_ticks = coverage["ticks"]
        prefix_receipts = coverage["receipt_accepted"] + coverage["receipt_failed"]
        prefix_answers = coverage["answers"]

        for step in range(TAIL_STEPS):
            action = rng.randrange(6)
            if action <= 1:
                if rng.random() < 0.5 and fake.comments:
                    cid = rng.choice(sorted(fake.comments))
                    item = fake.comments[cid]
                    if rng.random() < 0.5:
                        answer_counter[0] += 1
                        add_reply(cid, str(1000 + step * 10 + answer_counter[0]),
                                  author=rng.choice(["guest", "owner", "stranger"]),
                                  text=rng.choice(["你好", "hello", "null"]),
                                  mention=rng.random() < 0.7)
                    else:
                        item["quote"] = rng.choice(["q1", "q2", None])
                        item["is_whole"] = rng.random() < 0.2
                        item["is_solved"] = rng.random() < 0.15
                else:
                    add_thread(str(100 + step), str(2000 + step),
                               author=rng.choice(["guest", "owner", "stranger"]),
                               text=rng.choice(["中文", "text"]), mention=rng.random() < 0.7,
                               quote=rng.choice(["quote", None]), whole=rng.random() < 0.2)
            elif action == 2:
                mode = rng.choice(["observe", "confirm", "auto"])
                config["mode"] = mode
                monitor.mode = mode
                if mode == "confirm":
                    drafts = [row for row in self.snapshot(monitor).values() if row["state"] == "draft"]
                    config["approval"] = drafts[0]["code"] if drafts and rng.random() < 0.5 else ""
                else:
                    config["approval"] = ""
            elif action == 3:
                clock.now += rng.choice([1, 5, 30, 120, 400, 900, 1000])
            elif action == 4:
                drafts = [row for row in self.snapshot(monitor).values() if row["state"] == "draft"]
                if drafts and rng.random() < 0.5:
                    config["approval"] = drafts[0]["code"]
            if rng.random() < 0.8:
                tick()
                accepted = drain(fail_probability=0.1)
                for message in accepted:
                    if rng.random() < 0.8:
                        answer_counter[0] += 1
                        choice = rng.randrange(5)
                        if choice == 0:
                            text = json.dumps({"reply": "好的-%d-%d-%d" % (seed, step, answer_counter[0])},
                                              ensure_ascii=False)
                        elif choice == 1:
                            text = '{"reply":""}'
                        elif choice == 2:
                            text = "not json"
                        elif choice == 3:
                            text = "[" * 1200 + "]" * 1200
                        else:
                            text = json.dumps({"reply": "answer-%d-%d-%d" % (seed, step, answer_counter[0])})
                        answer(message, text)
                        if rng.random() < 0.1:
                            answer(message, json.dumps({"reply": "replay"}))
        return {"coverage": coverage, "states": states,
                "tail_transitions": sum(value for key, value in coverage.items() if isinstance(key, tuple))
                - prefix_transitions,
                "tail_ticks": coverage["ticks"] - prefix_ticks,
                "tail_receipts": coverage["receipt_accepted"] + coverage["receipt_failed"] - prefix_receipts,
                "tail_answers": coverage["answers"] - prefix_answers}

    def test_state_machine_properties_across_seeds(self):
        results = [self.run_seed(seed) for seed in range(SEEDS)]
        self.assertEqual(len(results), SEEDS)
        transitions = Counter()
        tails = Counter()
        for seed, result in enumerate(results):
            coverage = result["coverage"]
            self.assertGreaterEqual(coverage["ticks"], 20, "seed %d ticks" % seed)
            self.assertGreaterEqual(result["tail_ticks"], 10, "seed %d tail ticks" % seed)
            self.assertGreaterEqual(coverage["posts"], 1, "seed %d posts" % seed)
            self.assertGreaterEqual(coverage["answer_draft"], 1, "seed %d drafts" % seed)
            for state in ("queued", "accepted", "draft", "sent", "expired", "observed", "stale",
                          "failed", "skipped"):
                self.assertIn(state, result["states"], "seed %d missed %s" % (seed, state))
            transitions.update({key: value for key, value in coverage.items() if isinstance(key, tuple)})
            tails["transitions"] += result["tail_transitions"]
            tails["receipts"] += result["tail_receipts"]
            tails["answers"] += result["tail_answers"]
        self.assertGreaterEqual(sum(transitions.values()), SEEDS * 8)
        for transition in [("queued", "accepted"), ("accepted", "draft"), ("draft", "sent"),
                           ("queued", "expired"), ("draft", "stale"), ("accepted", "failed"),
                           ("accepted", "skipped"), (None, "observed")]:
            self.assertGreaterEqual(transitions[transition], SEEDS,
                                    "transition %s observed %d times" % (transition, transitions[transition]))
        self.assertGreaterEqual(tails["transitions"], SEEDS)
        self.assertGreaterEqual(tails["receipts"], 1)
        self.assertGreaterEqual(tails["answers"], 1)
        drafts = sum(result["coverage"]["drafts_entries"] for result in results)
        self.assertGreaterEqual(drafts, SEEDS // 2)


if __name__ == "__main__":
    unittest.main()
