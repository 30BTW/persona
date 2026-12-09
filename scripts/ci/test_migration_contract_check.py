import subprocess
import sys
import tempfile
from pathlib import Path
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import migration_contract_check as mcc  # noqa: E402


class ContractDDLUnitTests(unittest.TestCase):
    def _check(self, *migrations, part="manager"):
        files = [("2026120400000{0}_m{0}.sql".format(i), sql) for i, sql in enumerate(migrations, 1)]
        return mcc.check_sql_files(part, files)

    def test_repository_migrations_pass(self):
        violations = mcc.check(mcc.ROOT)
        self.assertEqual([], violations, "\n".join(violations))

    def test_expand_only_migrations_pass(self):
        v = self._check(
            """
            -- DROP TABLE mentioned in a comment must not trigger.
            /* ALTER TABLE foo DROP COLUMN bar; */
            CREATE TABLE items (
                id text PRIMARY KEY,
                status text NOT NULL CHECK (status IN ('open', 'closed')),
                note text NOT NULL DEFAULT 'DROP TABLE literal'
            );
            """,
            """
            ALTER TABLE items
                ADD COLUMN IF NOT EXISTS priority int NOT NULL DEFAULT 0,
                ADD COLUMN IF NOT EXISTS extra text,
                ADD COLUMN IF NOT EXISTS computed int GENERATED ALWAYS AS (priority + 1) STORED;
            CREATE TEMP TABLE scratch_ids (id text);
            DROP TABLE scratch_ids;
            """,
            """
            ALTER TABLE items DROP CONSTRAINT items_status_check;
            ALTER TABLE items ADD CONSTRAINT items_status_check CHECK (status IN ('open', 'closed', 'archived'));
            """,
            """
            ALTER TABLE items ADD COLUMN registered_at timestamptz;
            UPDATE items SET registered_at = now();
            ALTER TABLE items ALTER COLUMN registered_at SET NOT NULL;
            ALTER TABLE items ALTER COLUMN registered_at SET DEFAULT now();
            """,
            """
            CREATE OR REPLACE FUNCTION items_guard() RETURNS trigger LANGUAGE plpgsql AS $$
            BEGIN
                -- Function bodies are not top-level DDL.
                RETURN NEW;
            END $$;
            """,
        )
        self.assertEqual([], v)

    def test_drop_table_blocked(self):
        v = self._check(
            "CREATE TABLE legacy (id text PRIMARY KEY);",
            "DROP TABLE IF EXISTS legacy;",
        )
        self.assertEqual(["drop_table"], [item[2] for item in v])

    def test_truncate_table_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY);",
            "TRUNCATE TABLE items;",
        )
        self.assertEqual(["truncate_table"], [item[2] for item in v])

    def test_drop_column_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, old_col text);",
            "ALTER TABLE items DROP COLUMN IF EXISTS old_col;",
        )
        self.assertEqual(["drop_column"], [item[2] for item in v])

    def test_alter_column_type_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, payload text);",
            "ALTER TABLE items ALTER COLUMN payload SET DATA TYPE jsonb USING payload::jsonb;",
        )
        self.assertEqual(["alter_column_type"], [item[2] for item in v])

    def test_rename_table_and_column_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, title text);",
            "ALTER TABLE items RENAME COLUMN title TO name;",
            "ALTER TABLE items RENAME TO records;",
        )
        self.assertEqual(["rename_column", "rename_table"], [item[2] for item in v])

    def test_add_not_null_without_default_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY);",
            "ALTER TABLE items ADD COLUMN required_col text NOT NULL;",
        )
        self.assertEqual(["add_not_null_no_default"], [item[2] for item in v])

    def test_set_not_null_without_default_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, opt text);",
            "ALTER TABLE items ALTER COLUMN opt SET NOT NULL;",
        )
        self.assertEqual(["set_not_null_no_default"], [item[2] for item in v])

    def test_set_not_null_with_prior_default_allowed(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, opt text DEFAULT '');",
            "ALTER TABLE items ALTER COLUMN opt SET NOT NULL;",
        )
        self.assertEqual([], v)

    def test_drop_primary_key_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY);",
            "ALTER TABLE items DROP CONSTRAINT items_pkey;",
        )
        self.assertEqual(["drop_primary_key"], [item[2] for item in v])

    def test_narrow_check_constraint_blocked(self):
        v = self._check(
            "CREATE TABLE blockers (id text PRIMARY KEY, state text NOT NULL CHECK (state IN ('waiting', 'active', 'done')));",
            """
            ALTER TABLE blockers DROP CONSTRAINT blockers_state_check;
            ALTER TABLE blockers ADD CONSTRAINT blockers_state_check CHECK (state IN ('active', 'done'));
            """,
        )
        self.assertEqual(["narrow_check_constraint"], [item[2] for item in v])

    def test_destructive_ddl_inside_do_block_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, old_col text);",
            """
            DO $$
            BEGIN
                IF to_regclass('items') IS NOT NULL THEN
                    ALTER TABLE items DROP COLUMN old_col;
                END IF;
            END $$;
            """,
        )
        self.assertEqual(["drop_column"], [item[2] for item in v])

    def test_destructive_ddl_inside_do_elsif_loop_and_exception_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, a text, b text, c text, d text);",
            """
            DO $$
            BEGIN
                IF false THEN
                    NULL;
                ELSIF to_regclass('items') IS NOT NULL THEN
                    ALTER TABLE items DROP COLUMN a;
                ELSEIF true THEN
                    ALTER TABLE items DROP COLUMN b;
                END IF;
                FOR i IN 1..1 LOOP
                    ALTER TABLE items DROP COLUMN c;
                END LOOP;
            EXCEPTION WHEN others THEN
                ALTER TABLE items DROP COLUMN d;
            END $$;
            """,
        )
        self.assertEqual(["drop_column", "drop_column", "drop_column", "drop_column"], [item[2] for item in v])

    def test_set_not_null_after_or_before_drop_default_in_same_migration_blocked(self):
        cases = (
            """
            ALTER TABLE items ALTER COLUMN opt SET DEFAULT '';
            ALTER TABLE items ALTER COLUMN opt DROP DEFAULT;
            ALTER TABLE items ALTER COLUMN opt SET NOT NULL;
            """,
            """
            ALTER TABLE items ALTER COLUMN opt SET NOT NULL;
            ALTER TABLE items ALTER COLUMN opt SET DEFAULT '';
            ALTER TABLE items ALTER COLUMN opt DROP DEFAULT;
            """,
            """
            ALTER TABLE items ALTER COLUMN opt SET DEFAULT '';
            ALTER TABLE items ALTER COLUMN opt SET NOT NULL;
            ALTER TABLE items ALTER COLUMN opt DROP DEFAULT;
            """,
        )
        for sql in cases:
            with self.subTest(sql=sql.strip()):
                v = self._check("CREATE TABLE items (id text PRIMARY KEY, opt text);", sql)
                self.assertEqual(["set_not_null_no_default"], [item[2] for item in v])

    def test_base_option_catches_edited_historical_migration(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            mig = repo / "server/internal/db/migrations/hub/20261204000001_init.sql"
            mig.parent.mkdir(parents=True)
            mig.write_text("CREATE TABLE items (id text PRIMARY KEY);\n", encoding="utf-8")
            subprocess.run(["git", "-C", tmp, "init", "-q"], check=True)
            subprocess.run(["git", "-C", tmp, "add", "-A"], check=True)
            subprocess.run(
                ["git", "-C", tmp, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "base"],
                check=True,
            )
            base_sha = subprocess.check_output(["git", "-C", tmp, "rev-parse", "HEAD"], text=True).strip()
            mig.write_text("CREATE TABLE items (id text PRIMARY KEY, extra text);\n", encoding="utf-8")
            violations = mcc.check(repo, base=base_sha)
            self.assertTrue(any("was edited" in line for line in violations), violations)


if __name__ == "__main__":
    unittest.main()
