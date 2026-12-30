-- The existing row guard remains in force for every writer. The Manager
-- installs this additional trigger for an explicit restore of the pinned space.
CREATE FUNCTION health_reconnect_installation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    SELECT (extract(epoch FROM s.installed_at) * 1000000)::bigint
      INTO STRICT NEW.installation_generation
      FROM extension_storage_spaces s
      WHERE s.id = OLD.target_space_id AND s.extension_key = OLD.target_extension
        AND s.plugin = OLD.target_storage_key AND NOT s.retained;
    RETURN NEW;
END;
$$;
