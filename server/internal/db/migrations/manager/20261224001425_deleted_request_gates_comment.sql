-- The table keeps two kinds of rows now. Its columns, and what reads the rows of the first kind, stay as they are.
COMMENT ON TABLE deleted_request_gates IS
    'what the ids of deleted to-dos still say, and nothing else of them. The id alone, for good: a request whose pieces wait for accepted results. "untold:" and the id: a to-do the extensions are not to be told of, until it is known that they were shown it, else for good; no to-do has such an id, so what looks for a request never finds it';
