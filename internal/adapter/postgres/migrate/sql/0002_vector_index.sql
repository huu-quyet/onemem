-- An external vector index (Qdrant or Milvus) is a copy of memory_facts.embedding.
-- PostgreSQL keeps the vectors, so the copy can be rebuilt at any time.

-- The copy the server keeps up to date. An empty backend means pgvector alone.
CREATE TABLE onemem.vector_index_state (
  id          text PRIMARY KEY CHECK (id = 'default'),
  backend     text NOT NULL DEFAULT '',
  collection  text NOT NULL DEFAULT '',
  -- False until every vector stored before the switch has been copied.
  ready       boolean NOT NULL DEFAULT false,
  -- Collections that were replaced and may still hold vectors, as backend/name.
  retired     text[] NOT NULL DEFAULT '{}',
  updated_at  timestamptz NOT NULL DEFAULT now(),
  CHECK ((backend = '') = (collection = ''))
);
INSERT INTO onemem.vector_index_state (id) VALUES ('default');

-- Facts whose copy may be stale: one row for each fact. It says nothing about what
-- changed, because the worker reads the fact as it is when it sends it. There is no
-- foreign key: the row has to outlive the fact, the user and the tenant, or their
-- vectors would stay in the copy.
CREATE SEQUENCE onemem.vector_outbox_version;
CREATE TABLE onemem.vector_outbox (
  fact_id    uuid PRIMARY KEY,
  tenant_id  uuid NOT NULL,
  user_id    uuid NOT NULL,
  -- Changes with every write, so that finishing an old one keeps a newer one.
  version    bigint NOT NULL DEFAULT nextval('onemem.vector_outbox_version'),
  queued_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX vector_outbox_version_idx ON onemem.vector_outbox (version);

ALTER TABLE onemem.vector_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE onemem.vector_outbox FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON onemem.vector_outbox
  USING (tenant_id = onemem.current_tenant())
  WITH CHECK (tenant_id = onemem.current_tenant());
CREATE POLICY owner_access ON onemem.vector_outbox TO onemem_owner USING (true) WITH CHECK (true);

-- A trigger, because facts also disappear through cascades from users and tenants.
-- It names no column in its definition: "onemem embed init" changes the type of
-- the embedding column, which PostgreSQL refuses while a trigger depends on it.
CREATE FUNCTION onemem.queue_vector_change() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
DECLARE
  f onemem.memory_facts;
BEGIN
  IF TG_OP = 'INSERT' THEN
    IF NEW.embedding IS NULL THEN RETURN NULL; END IF;
  ELSIF TG_OP = 'DELETE' THEN
    IF OLD.embedding IS NULL THEN RETURN NULL; END IF;
  ELSIF OLD.embedding IS NULL AND NEW.embedding IS NULL THEN
    RETURN NULL;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM onemem.vector_index_state WHERE backend <> '') THEN
    RETURN NULL;
  END IF;
  IF TG_OP = 'UPDATE' AND OLD.embedding::text IS NOT DISTINCT FROM NEW.embedding::text THEN
    RETURN NULL;
  END IF;
  IF TG_OP = 'DELETE' THEN f := OLD; ELSE f := NEW; END IF;
  INSERT INTO onemem.vector_outbox AS o (fact_id, tenant_id, user_id)
  VALUES (f.id, f.tenant_id, f.user_id)
  ON CONFLICT (fact_id) DO UPDATE SET version = EXCLUDED.version, queued_at = o.queued_at;
  RETURN NULL;
END $$;
CREATE TRIGGER memory_facts_vector_change
  AFTER INSERT OR UPDATE OR DELETE ON onemem.memory_facts
  FOR EACH ROW EXECUTE FUNCTION onemem.queue_vector_change();

-- Points the server at another copy and queues every vector for it. The lock waits
-- for open writes: one that started before the switch would not be queued.
CREATE FUNCTION onemem.set_vector_index(p_backend text, p_collection text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
BEGIN
  LOCK TABLE onemem.memory_facts IN SHARE ROW EXCLUSIVE MODE;
  UPDATE onemem.vector_index_state
     SET retired = array_remove(CASE WHEN backend = '' OR backend || '/' || collection = ANY(retired) THEN retired
                                     ELSE retired || (backend || '/' || collection) END,
                                p_backend || '/' || p_collection),
         backend = p_backend, collection = p_collection, ready = false, updated_at = now();
  DELETE FROM onemem.vector_outbox;
  IF p_backend <> '' THEN
    INSERT INTO onemem.vector_outbox (fact_id, tenant_id, user_id)
    SELECT id, tenant_id, user_id FROM onemem.memory_facts WHERE embedding IS NOT NULL;
  END IF;
END $$;

-- The copy answers searches from now on, unless the target changed meanwhile.
CREATE FUNCTION onemem.vector_index_ready(p_backend text, p_collection text) RETURNS boolean
LANGUAGE sql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  WITH done AS (
    UPDATE onemem.vector_index_state SET ready = true, updated_at = now()
     WHERE backend = p_backend AND collection = p_collection RETURNING 1)
  SELECT EXISTS (SELECT 1 FROM done)
$$;

-- The next facts to copy, across tenants. Coordinates only, as in pending_work.
CREATE FUNCTION onemem.next_vector_changes(max_rows integer) RETURNS TABLE(fact_id text, tenant_id text, user_id text, version bigint)
LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  SELECT o.fact_id::text, o.tenant_id::text, o.user_id::text, o.version
    FROM onemem.vector_outbox o ORDER BY o.version LIMIT greatest(max_rows, 0)
$$;

-- A row that a writer holds is about to change. It is skipped and sent again, so
-- this never waits for a writer that waits for it.
CREATE FUNCTION onemem.finish_vector_changes(p_facts uuid[], p_versions bigint[]) RETURNS void
LANGUAGE sql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  WITH done AS (
    SELECT o.fact_id FROM onemem.vector_outbox o
      JOIN unnest(p_facts, p_versions) AS d(fact_id, version) ON o.fact_id = d.fact_id AND o.version = d.version
       FOR UPDATE OF o SKIP LOCKED)
  DELETE FROM onemem.vector_outbox o USING done WHERE o.fact_id = done.fact_id
$$;

-- Pages through the ids of every stored vector, to compare them with the copy.
CREATE FUNCTION onemem.embedded_facts(p_after text, max_rows integer) RETURNS TABLE(fact_id text)
LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  SELECT f.id::text FROM onemem.memory_facts f
   WHERE f.embedding IS NOT NULL AND (p_after = '' OR f.id > nullif(p_after, '')::uuid)
   ORDER BY f.id LIMIT greatest(max_rows, 0)
$$;

-- Queues facts that the copy turned out to lack.
CREATE FUNCTION onemem.queue_vectors(p_facts uuid[]) RETURNS void
LANGUAGE sql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  INSERT INTO onemem.vector_outbox (fact_id, tenant_id, user_id)
  SELECT id, tenant_id, user_id FROM onemem.memory_facts WHERE id = ANY(p_facts)
  ON CONFLICT (fact_id) DO NOTHING
$$;

-- A replaced collection is gone.
CREATE FUNCTION onemem.vector_index_dropped(p_backend text, p_collection text) RETURNS void
LANGUAGE sql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  UPDATE onemem.vector_index_state SET retired = array_remove(retired, p_backend || '/' || p_collection)
$$;

-- How far the copy is behind. Two numbers for the metrics, and no ids.
CREATE FUNCTION onemem.vector_queue() RETURNS TABLE(waiting bigint, oldest_seconds double precision)
LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  SELECT count(*), coalesce(extract(epoch FROM now() - min(queued_at)), 0)::float8 FROM onemem.vector_outbox
$$;

GRANT SELECT ON onemem.vector_index_state TO onemem_app, onemem_readonly;
GRANT SELECT, INSERT, UPDATE, DELETE ON onemem.vector_outbox TO onemem_app;
GRANT SELECT ON onemem.vector_outbox TO onemem_readonly;
GRANT USAGE, SELECT ON SEQUENCE onemem.vector_outbox_version TO onemem_app;
REVOKE ALL ON FUNCTION onemem.queue_vector_change(), onemem.set_vector_index(text, text),
  onemem.vector_index_ready(text, text), onemem.next_vector_changes(integer),
  onemem.finish_vector_changes(uuid[], bigint[]), onemem.vector_queue(),
  onemem.embedded_facts(text, integer), onemem.queue_vectors(uuid[]), onemem.vector_index_dropped(text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION onemem.set_vector_index(text, text), onemem.vector_index_ready(text, text),
  onemem.next_vector_changes(integer), onemem.finish_vector_changes(uuid[], bigint[]),
  onemem.vector_queue(), onemem.embedded_facts(text, integer), onemem.queue_vectors(uuid[]),
  onemem.vector_index_dropped(text, text) TO onemem_app;
