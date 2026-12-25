-- OneMem schema. PostgreSQL 16+ with pgvector.
--
-- One file creates the whole database. The migration runner executes it in one
-- transaction as the schema owner, which does not have to be a superuser. The
-- server does not serve several tenants as the owner: it logs in as a NOINHERIT
-- role and switches to onemem_app, and every transaction sets onemem.tenant_id,
-- which the row-level security policies compare.

CREATE EXTENSION IF NOT EXISTS vector;
CREATE SCHEMA IF NOT EXISTS onemem;

-- ---------------------------------------------------------------------------
-- 0. Roles and helpers
-- ---------------------------------------------------------------------------
DO $$
DECLARE r record;
BEGIN
  -- Roles are shared by the whole cluster, so they may exist already and belong to
  -- somebody else. Each statement therefore runs only when it is needed: an owner
  -- that may not manage roles can migrate once an administrator has prepared them.
  FOR r IN SELECT * FROM (VALUES
      ('onemem_app',      'NOLOGIN NOINHERIT'),  -- the server, under RLS
      ('onemem_readonly', 'NOLOGIN'),            -- stats and doctor probes
      ('onemem_owner',    'NOLOGIN')             -- the schema owner, see section 9
    ) AS v(name, options)
  LOOP
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r.name) THEN
      EXECUTE format('CREATE ROLE %I %s', r.name, r.options);
    END IF;
  END LOOP;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onemem_app' AND rolinherit) THEN
    ALTER ROLE onemem_app NOINHERIT;
  END IF;

  IF NOT pg_has_role(current_user, 'onemem_owner', 'USAGE') THEN
    BEGIN
      EXECUTE format('GRANT onemem_owner TO %I WITH INHERIT TRUE', current_user);
    EXCEPTION WHEN insufficient_privilege THEN
      RAISE EXCEPTION 'the schema owner % must be a member of onemem_owner', current_user
        USING ERRCODE = '42501',
              HINT = format('As an administrator, run: GRANT onemem_owner TO %I WITH INHERIT TRUE;', current_user);
    END;
  END IF;
  -- Embedded mode serves on the owner's login and still switches to onemem_app.
  IF NOT pg_has_role(current_user, 'onemem_app', 'SET') THEN
    BEGIN
      EXECUTE format('GRANT onemem_app TO %I WITH INHERIT FALSE, SET TRUE', current_user);
    EXCEPTION WHEN insufficient_privilege THEN
      RAISE WARNING '% cannot switch to onemem_app: embedded mode will not start on this login', current_user;
    END;
  END IF;
END $$;

CREATE FUNCTION onemem.current_tenant() RETURNS uuid
LANGUAGE sql STABLE
AS $$
  SELECT nullif(current_setting('onemem.tenant_id', true), '')::uuid
$$;

CREATE FUNCTION onemem.touch_updated_at() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
  NEW.updated_at = now();
  RETURN NEW;
END;
$$;

-- ---------------------------------------------------------------------------
-- 1. Tenants and identity
-- ---------------------------------------------------------------------------
-- Every business row belongs to one tenant. The link and token tables are reachable
-- only through the SECURITY DEFINER resolvers below, never by the application role.

CREATE TABLE onemem.tenants (
  id           uuid PRIMARY KEY,
  slug         text NOT NULL CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,62}$'),
  name         text NOT NULL,
  settings     jsonb NOT NULL DEFAULT '{}'::jsonb,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  disabled_at  timestamptz,
  UNIQUE (slug)
);

-- Memory policy per tenant; without a row the server policy file applies.
CREATE TABLE onemem.tenant_policies (
  tenant_id       uuid PRIMARY KEY,
  policy          jsonb NOT NULL CHECK (jsonb_typeof(policy) = 'object'),
  policy_version  text NOT NULL CHECK (policy_version ~ '^[0-9a-f]{12,64}$'),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  updated_by      text NOT NULL DEFAULT 'cli',
  FOREIGN KEY (tenant_id) REFERENCES onemem.tenants(id) ON DELETE CASCADE
);

-- Policy override for one project (scope_key) of a tenant.
CREATE TABLE onemem.project_policies (
  tenant_id       uuid NOT NULL,
  scope_key       text NOT NULL CHECK (scope_key ~ '^prj_[0-9a-f]{16}$'),
  policy          jsonb NOT NULL,
  policy_version  text NOT NULL CHECK (policy_version ~ '^[0-9a-f]{12}$'),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  updated_by      text NOT NULL,
  PRIMARY KEY (tenant_id, scope_key),
  FOREIGN KEY (tenant_id) REFERENCES onemem.tenants(id) ON DELETE CASCADE
);

-- kind separates people from service principals, so SCIM never adopts a machine
-- identity. epoch_hot and epoch_cold version the per-user caches.
CREATE TABLE onemem.users (
  id            uuid PRIMARY KEY,
  tenant_id     uuid NOT NULL,
  external_ref  text,
  display_name  text,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  epoch_cold    bigint NOT NULL DEFAULT 1,
  epoch_hot     bigint NOT NULL DEFAULT 1,
  disabled_at   timestamptz,
  kind          text NOT NULL DEFAULT 'user',
  UNIQUE (tenant_id, id),
  FOREIGN KEY (tenant_id) REFERENCES onemem.tenants(id) ON DELETE CASCADE,
  CONSTRAINT users_kind_chk CHECK (kind IN ('user', 'service'))
);
CREATE UNIQUE INDEX users_external_ref_uq ON onemem.users (tenant_id, external_ref) WHERE (external_ref IS NOT NULL);

-- A group shares skills and procedures between some users of a tenant. ref is the
-- caller's own id of it, for example an org path.
CREATE TABLE onemem.groups (
  tenant_id   uuid NOT NULL,
  ref         text NOT NULL CHECK (ref ~ '^[!-~]{1,200}$'),
  name        text NOT NULL DEFAULT '',
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, ref),
  FOREIGN KEY (tenant_id) REFERENCES onemem.tenants(id) ON DELETE CASCADE
);

-- Members kept here add to the groups a credential asserts for one request.
CREATE TABLE onemem.group_members (
  tenant_id   uuid NOT NULL,
  group_ref   text NOT NULL,
  user_id     uuid NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, group_ref, user_id),
  FOREIGN KEY (tenant_id, group_ref) REFERENCES onemem.groups(tenant_id, ref) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX group_members_user_idx ON onemem.group_members (tenant_id, user_id);

-- An agent id is registered by its first event.
CREATE TABLE onemem.agents (
  tenant_id     uuid NOT NULL,
  agent_key     text NOT NULL CHECK (agent_key ~ '^[a-z][a-z0-9-]{1,31}$'),
  name          text NOT NULL,
  adapter       text NOT NULL,
  host_version  text,
  config        jsonb NOT NULL DEFAULT '{}'::jsonb,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, agent_key),
  FOREIGN KEY (tenant_id) REFERENCES onemem.tenants(id) ON DELETE CASCADE
);

CREATE TABLE onemem.tenant_links (
  issuer       text NOT NULL,
  external_id  text NOT NULL,
  tenant_id    uuid NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (issuer, external_id),
  UNIQUE (tenant_id, issuer),
  FOREIGN KEY (tenant_id) REFERENCES onemem.tenants(id) ON DELETE CASCADE
);

CREATE TABLE onemem.user_links (
  tenant_id    uuid NOT NULL,
  issuer       text NOT NULL,
  external_id  text NOT NULL,
  user_id      uuid NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, issuer, external_id),
  UNIQUE (user_id, issuer),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);

-- Only the hash of a token is stored.
CREATE TABLE onemem.api_tokens (
  id            uuid PRIMARY KEY,
  tenant_id     uuid NOT NULL,
  user_id       uuid NOT NULL,
  name          text NOT NULL,
  prefix        text NOT NULL,
  token_hash    bytea NOT NULL,
  scopes        text[] NOT NULL DEFAULT '{memory.read,memory.write}'::text[],
  created_at    timestamptz NOT NULL DEFAULT now(),
  expires_at    timestamptz,
  last_used_at  timestamptz,
  revoked_at    timestamptz,
  UNIQUE (prefix),
  UNIQUE (token_hash),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX api_tokens_tenant_user_idx ON onemem.api_tokens (tenant_id, user_id);

-- ---------------------------------------------------------------------------
-- 2. Journal
-- ---------------------------------------------------------------------------
-- events is append-only and is the source of truth: every table under "Memory" can
-- be traced back to it through source_event_ids.

CREATE TABLE onemem.sessions (
  id                 uuid PRIMARY KEY,
  tenant_id          uuid NOT NULL,
  user_id            uuid NOT NULL,
  agent_id           text NOT NULL,
  host_session_id    text NOT NULL,
  parent_session_id  uuid,
  branch_id          uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
  source             text NOT NULL CHECK (source IN ('startup', 'resume', 'clear', 'compact', 'fork')),
  status             text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'ended', 'crashed')),
  cwd                text,
  model              text,
  started_at         timestamptz NOT NULL,
  ended_at           timestamptz,
  last_seq           bigint NOT NULL DEFAULT '-1'::integer,
  metadata           jsonb NOT NULL DEFAULT '{}'::jsonb,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, user_id, agent_id, host_session_id),
  UNIQUE (tenant_id, id),
  FOREIGN KEY (tenant_id, agent_id) REFERENCES onemem.agents(tenant_id, agent_key),
  FOREIGN KEY (tenant_id) REFERENCES onemem.tenants(id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, parent_session_id) REFERENCES onemem.sessions(tenant_id, id),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id)
);
CREATE INDEX sessions_active_idx ON onemem.sessions (tenant_id, user_id, updated_at DESC) WHERE (status = 'active');
CREATE INDEX sessions_user_started_idx ON onemem.sessions (tenant_id, user_id, started_at DESC);

CREATE TABLE onemem.events (
  id                 uuid PRIMARY KEY,
  tenant_id          uuid NOT NULL,
  user_id            uuid NOT NULL,
  agent_id           text NOT NULL,
  session_id         uuid NOT NULL,
  branch_id          uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000' CHECK (branch_id = '00000000-0000-0000-0000-000000000000'),
  seq                bigint NOT NULL CHECK (seq >= 0),
  turn_id            text,
  run_id             text,
  parent_run_id      text CHECK ((parent_run_id IS NULL) OR ((run_id IS NOT NULL) AND (run_id <> parent_run_id))),
  kind               text NOT NULL CHECK (kind IN ('session_start', 'session_end', 'turn', 'tool_call', 'tool_result', 'compaction', 'note', 'decision')),
  role               text CHECK (role IN ('user', 'assistant', 'system', 'tool')),
  ts                 timestamptz NOT NULL,
  received_at        timestamptz NOT NULL DEFAULT now(),
  content            text,
  content_ref        jsonb,
  content_bytes      integer CHECK ((content_bytes IS NULL) OR (content_bytes >= 0)),
  content_sha256     bytea,
  tool               jsonb CHECK ((tool IS NULL) OR (jsonb_typeof(tool) = 'object')),
  tokens             jsonb,
  session            jsonb,
  compaction         jsonb CHECK ((compaction IS NULL) OR (jsonb_typeof(compaction) = 'object')),
  decision           jsonb CHECK ((decision IS NULL) OR (jsonb_typeof(decision) = 'object')),
  note               jsonb CHECK ((note IS NULL) OR (jsonb_typeof(note) = 'object')),
  provenance         jsonb NOT NULL CHECK ((provenance IS NULL) OR (jsonb_typeof(provenance) = 'object')),
  privacy            jsonb,
  caused_by          uuid,
  extra              jsonb,
  -- The project the event belongs to. It has its own column because extra may be
  -- encrypted, and the recall filter and the scope of derived rows depend on it.
  scope_key          text NOT NULL DEFAULT '' CHECK ((scope_key = '') OR (scope_key ~ '^prj_[0-9a-f]{16}$')),
  content_tsv        tsvector GENERATED ALWAYS AS (to_tsvector('simple', COALESCE(content, ''))) STORED,
  content_truncated  boolean NOT NULL DEFAULT false,
  UNIQUE (tenant_id, session_id, seq),
  FOREIGN KEY (tenant_id, session_id) REFERENCES onemem.sessions(tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id),
  CHECK ((kind = 'turn') = (role IS NOT NULL)),
  CHECK ((kind NOT IN ('turn', 'tool_result', 'note', 'decision')) OR (content IS NOT NULL) OR (content_ref IS NOT NULL))
);
CREATE UNIQUE INDEX events_compaction_generation_uq ON onemem.events (tenant_id, user_id, session_id, (((compaction ->> 'generation'))::integer)) WHERE ((kind = 'compaction') AND ((compaction ->> 'phase') = 'post'));
CREATE INDEX events_content_tsv_idx ON onemem.events USING gin (content_tsv);
CREATE INDEX events_kind_ts_idx ON onemem.events (tenant_id, kind, ts DESC);
CREATE INDEX events_short_retention_idx ON onemem.events (tenant_id, received_at) WHERE ((privacy ->> 'retention_class') = 'short');
CREATE INDEX events_tool_call_idx ON onemem.events (tenant_id, ((tool ->> 'call_id'))) WHERE (kind IN ('tool_call', 'tool_result'));
CREATE INDEX events_user_ts_idx ON onemem.events (tenant_id, user_id, ts DESC);

-- ---------------------------------------------------------------------------
-- 3. Memory
-- ---------------------------------------------------------------------------

CREATE TABLE onemem.entities (
  id               uuid PRIMARY KEY,
  tenant_id        uuid NOT NULL,
  user_id          uuid NOT NULL,
  name             text NOT NULL,
  entity_type      text NOT NULL DEFAULT 'thing',
  aliases          text[] NOT NULL DEFAULT '{}',
  embedding        vector(1024),
  embedding_model  text,
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, user_id, entity_type, name),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX entities_name_idx ON onemem.entities (tenant_id, user_id, lower(name));

-- Bitemporal: valid_* is when the fact held, tx_* is when the hub believed it.
CREATE TABLE onemem.memory_facts (
  id                uuid PRIMARY KEY,
  tenant_id         uuid NOT NULL,
  user_id           uuid NOT NULL,
  agent_id          text,
  scope             text NOT NULL DEFAULT 'user' CHECK (scope IN ('user', 'agent', 'session', 'project', 'global')),
  kind              text NOT NULL DEFAULT 'fact' CHECK (kind IN ('fact', 'preference', 'entity', 'relation', 'event')),
  subject           text,
  predicate         text,
  object            text,
  statement         text NOT NULL,
  confidence        double precision NOT NULL DEFAULT 1.0 CHECK ((confidence >= 0) AND (confidence <= 1)),
  valid_from        timestamptz NOT NULL DEFAULT now(),
  valid_to          timestamptz,
  tx_from           timestamptz NOT NULL DEFAULT now(),
  tx_to             timestamptz,
  supersedes_id     uuid,
  source_event_ids  uuid[] NOT NULL DEFAULT '{}' CHECK (cardinality(source_event_ids) <= 128),
  embedding         vector(1024),
  embedding_model   text,
  embed_attempts    integer NOT NULL DEFAULT 0,
  embed_after       timestamptz,
  privacy           jsonb,
  extra             jsonb,
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  statement_tsv     tsvector GENERATED ALWAYS AS (to_tsvector('simple', statement)) STORED,
  scope_key         text NOT NULL DEFAULT '' CHECK ((scope_key = '') OR (scope_key ~ '^prj_[0-9a-f]{16}$')),
  FOREIGN KEY (supersedes_id) REFERENCES onemem.memory_facts(id),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE,
  CHECK ((valid_to IS NULL) OR (valid_to > valid_from)),
  CHECK ((tx_to IS NULL) OR (tx_to > tx_from)),
  CONSTRAINT memory_facts_project_key_check CHECK ((scope <> 'project') OR (scope_key <> ''))
);
CREATE INDEX facts_current_idx ON onemem.memory_facts (tenant_id, user_id, kind, valid_from DESC) WHERE ((valid_to IS NULL) AND (tx_to IS NULL));
CREATE INDEX facts_embedding_idx ON onemem.memory_facts USING hnsw (embedding vector_cosine_ops) WITH (m = 16, ef_construction = 64) WHERE (embedding IS NOT NULL);
CREATE INDEX facts_short_retention_idx ON onemem.memory_facts (tenant_id, created_at) WHERE ((privacy ->> 'retention_class') = 'short');
CREATE INDEX facts_scope_key_idx ON onemem.memory_facts (tenant_id, user_id, scope_key) WHERE (scope_key <> '');
CREATE INDEX facts_source_events_idx ON onemem.memory_facts USING gin (source_event_ids);
CREATE INDEX facts_statement_tsv_idx ON onemem.memory_facts USING gin (statement_tsv);
CREATE INDEX facts_subject_idx ON onemem.memory_facts (tenant_id, user_id, subject, predicate) WHERE (valid_to IS NULL);

-- Edges of the entity graph.
CREATE TABLE onemem.fact_entities (
  tenant_id  uuid NOT NULL,
  fact_id    uuid NOT NULL,
  entity_id  uuid NOT NULL,
  role       text NOT NULL CHECK (role IN ('subject', 'object', 'context')),
  PRIMARY KEY (fact_id, entity_id, role),
  FOREIGN KEY (entity_id) REFERENCES onemem.entities(id) ON DELETE CASCADE,
  FOREIGN KEY (fact_id) REFERENCES onemem.memory_facts(id) ON DELETE CASCADE
);
CREATE INDEX fact_entities_entity_idx ON onemem.fact_entities (tenant_id, entity_id);

CREATE TABLE onemem.profiles (
  id                uuid PRIMARY KEY,
  tenant_id         uuid NOT NULL,
  user_id           uuid NOT NULL,
  agent_id          text NOT NULL DEFAULT '',
  version           integer NOT NULL CHECK (version >= 1),
  content           jsonb NOT NULL,
  rendered          text NOT NULL,
  token_count       integer NOT NULL CHECK (token_count >= 0),
  source_event_ids  uuid[] NOT NULL DEFAULT '{}',
  is_active         boolean NOT NULL DEFAULT false,
  created_at        timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, user_id, agent_id, version),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX profiles_one_active_idx ON onemem.profiles (tenant_id, user_id, agent_id) WHERE is_active;

CREATE TABLE onemem.decisions (
  id                uuid PRIMARY KEY,
  tenant_id         uuid NOT NULL,
  user_id           uuid NOT NULL,
  agent_id          text,
  session_id        uuid,
  event_id          uuid NOT NULL,
  scope             text NOT NULL DEFAULT 'user' CHECK (scope IN ('user', 'agent', 'session', 'project', 'global')),
  scope_key         text NOT NULL DEFAULT '' CHECK ((scope_key = '') OR (scope_key ~ '^prj_[0-9a-f]{16}$')),
  status            text NOT NULL CHECK (status IN ('proposed', 'accepted', 'rejected', 'superseded')),
  topic             text NOT NULL DEFAULT '',
  statement         text NOT NULL,
  rationale         text NOT NULL DEFAULT '',
  alternatives      text[] NOT NULL DEFAULT '{}' CHECK (cardinality(alternatives) <= 16),
  confirmed_by      uuid,
  confirmed_at      timestamptz,
  -- The event id of the decision this one replaces.
  supersedes_id     uuid,
  -- When the decision was in force. valid_from is NULL for one never accepted.
  valid_from        timestamptz,
  valid_to          timestamptz,
  source_event_ids  uuid[] NOT NULL DEFAULT '{}' CHECK (cardinality(source_event_ids) <= 128),
  search_tsv        tsvector GENERATED ALWAYS AS (to_tsvector('simple', statement || ' ' || topic || ' ' || rationale)) STORED,
  -- No vector index: a query scans one user's register, which stays small.
  embedding         vector(1024),
  embedding_model   text,
  embed_attempts    integer NOT NULL DEFAULT 0,
  embed_after       timestamptz,
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  CHECK (valid_to IS NULL OR valid_from IS NULL OR valid_to > valid_from),
  UNIQUE (tenant_id, event_id),
  FOREIGN KEY (tenant_id) REFERENCES onemem.tenants(id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE,
  CHECK ((scope <> 'project') OR (scope_key <> ''))
);
CREATE INDEX decisions_scope_idx ON onemem.decisions (tenant_id, user_id, scope_key, created_at DESC);
CREATE INDEX decisions_session_idx ON onemem.decisions (tenant_id, session_id, created_at DESC) WHERE (session_id IS NOT NULL);
CREATE INDEX decisions_supersedes_idx ON onemem.decisions (tenant_id, supersedes_id) WHERE (supersedes_id IS NOT NULL);
CREATE INDEX decisions_search_tsv_idx ON onemem.decisions USING gin (search_tsv);

CREATE TABLE onemem.lessons (
  id                uuid PRIMARY KEY,
  tenant_id         uuid NOT NULL,
  user_id           uuid NOT NULL,
  agent_id          text,
  event_id          uuid NOT NULL,
  decision_id       uuid,
  scope             text NOT NULL DEFAULT 'user' CHECK (scope IN ('user', 'agent', 'session', 'project', 'global')),
  scope_key         text NOT NULL DEFAULT '' CHECK ((scope_key = '') OR (scope_key ~ '^prj_[0-9a-f]{16}$')),
  statement         text NOT NULL,
  mistake           text NOT NULL DEFAULT '',
  guard             text NOT NULL DEFAULT '',
  confidence        double precision NOT NULL DEFAULT 0.7 CHECK ((confidence >= 0) AND (confidence <= 1)),
  source_event_ids  uuid[] NOT NULL DEFAULT '{}' CHECK (cardinality(source_event_ids) <= 128),
  search_tsv        tsvector GENERATED ALWAYS AS (to_tsvector('simple', statement || ' ' || mistake || ' ' || guard)) STORED,
  created_at        timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, event_id),
  FOREIGN KEY (decision_id) REFERENCES onemem.decisions(id) ON DELETE SET NULL,
  FOREIGN KEY (tenant_id) REFERENCES onemem.tenants(id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE,
  CHECK ((scope <> 'project') OR (scope_key <> ''))
);
CREATE INDEX lessons_scope_idx ON onemem.lessons (tenant_id, user_id, scope_key, created_at DESC);
CREATE INDEX lessons_search_tsv_idx ON onemem.lessons USING gin (search_tsv);

-- What each turn worked with. One row per event, not a counter: a retry cannot
-- count twice, and forgetting an event takes its share of the count with it.
CREATE TABLE onemem.habit_observations (
  tenant_id    uuid NOT NULL,
  user_id      uuid NOT NULL,
  agent_id     text NOT NULL DEFAULT '',
  scope_key    text NOT NULL DEFAULT '' CHECK ((scope_key = '') OR (scope_key ~ '^prj_[0-9a-f]{16}$')),
  event_id     uuid NOT NULL,
  -- The turn, or the event when the host names no turn.
  turn_key     text NOT NULL,
  kind         text NOT NULL,
  entity_type  text NOT NULL DEFAULT '',
  entity_id    text NOT NULL,
  name         text NOT NULL,
  alias        text NOT NULL DEFAULT '',
  observed_at  timestamptz NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, event_id, kind, entity_type, entity_id),
  FOREIGN KEY (tenant_id) REFERENCES onemem.tenants(id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX habit_observations_user_idx ON onemem.habit_observations (tenant_id, user_id, kind, observed_at DESC);

CREATE TABLE onemem.episodes (
  id          uuid PRIMARY KEY,
  tenant_id   uuid NOT NULL,
  user_id     uuid NOT NULL,
  agent_id    text NOT NULL DEFAULT '',
  session_id  uuid,
  goal        text NOT NULL,
  actions     jsonb NOT NULL DEFAULT '[]'::jsonb CHECK ((jsonb_typeof(actions) = 'array') AND (jsonb_array_length(actions) <= 64)),
  outcome     text NOT NULL DEFAULT '',
  event_ids   uuid[] NOT NULL DEFAULT '{}' CHECK ((cardinality(event_ids) >= 1) AND (cardinality(event_ids) <= 512)),
  started_at  timestamptz NOT NULL,
  ended_at    timestamptz NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, session_id, started_at),
  FOREIGN KEY (tenant_id) REFERENCES onemem.tenants(id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, session_id) REFERENCES onemem.sessions(tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE,
  CHECK (ended_at >= started_at)
);
CREATE INDEX episodes_event_ids_idx ON onemem.episodes USING gin (event_ids);
CREATE INDEX episodes_session_idx ON onemem.episodes (tenant_id, user_id, session_id, started_at DESC);

CREATE TABLE onemem.skills (
  id                uuid PRIMARY KEY,
  tenant_id         uuid NOT NULL,
  -- user_id is set only for a row one user owns; created_by is who wrote it, so
  -- deleting a user keeps what they shared.
  owner_kind        text NOT NULL DEFAULT 'user' CHECK (owner_kind IN ('user', 'group', 'agent', 'tenant')),
  user_id           uuid,
  owner_agent       text NOT NULL DEFAULT '' CHECK ((owner_agent = '') OR (owner_agent ~ '^[a-z][a-z0-9-]{1,31}$')),
  owner_group       text,
  created_by        uuid,
  name              text NOT NULL,
  version           integer NOT NULL DEFAULT 1 CHECK (version >= 1),
  description       text NOT NULL,
  when_to_use       text NOT NULL,
  content           text NOT NULL,
  content_ref       jsonb,
  tags              text[] NOT NULL DEFAULT '{}',
  embedding         vector(1024),
  embedding_model   text,
  embed_attempts    integer NOT NULL DEFAULT 0,
  embed_after       timestamptz,
  status            text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'shadow', 'active', 'deprecated')),
  supersedes_id     uuid,
  source_event_ids  uuid[] NOT NULL DEFAULT '{}',
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  agent_ids         text[] NOT NULL DEFAULT '{}' CHECK (cardinality(agent_ids) <= 16),
  domains           text[] NOT NULL DEFAULT '{}' CHECK (cardinality(domains) <= 16),
  UNIQUE NULLS NOT DISTINCT (tenant_id, owner_kind, user_id, owner_agent, owner_group, name, version),
  CHECK ((owner_kind = 'user') = (user_id IS NOT NULL)),
  CHECK ((owner_kind = 'agent') = (owner_agent <> '')),
  CHECK ((owner_kind = 'group') = (owner_group IS NOT NULL)),
  FOREIGN KEY (tenant_id, owner_group) REFERENCES onemem.groups(tenant_id, ref) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, created_by) REFERENCES onemem.users(tenant_id, id) ON DELETE SET NULL (created_by),
  FOREIGN KEY (supersedes_id) REFERENCES onemem.skills(id),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX skills_active_idx ON onemem.skills (tenant_id, user_id, status, name);
CREATE INDEX skills_agent_ids_idx ON onemem.skills USING gin (agent_ids);
CREATE INDEX skills_body_fts_idx ON onemem.skills USING gin (to_tsvector('simple', ((((((name || ' ') || description) || ' ') || when_to_use) || ' ') || content)));
CREATE INDEX skills_domains_idx ON onemem.skills USING gin (domains);
CREATE UNIQUE INDEX skills_one_active_idx ON onemem.skills (tenant_id, owner_kind, user_id, owner_agent, owner_group, name) NULLS NOT DISTINCT WHERE (status = 'active');
CREATE INDEX skills_shared_idx ON onemem.skills (tenant_id, status, name) WHERE (user_id IS NULL);
CREATE INDEX skills_tags_idx ON onemem.skills USING gin (tags);

CREATE TABLE onemem.procedures (
  id                   uuid PRIMARY KEY,
  tenant_id            uuid NOT NULL,
  -- user_id is set only for a row one user owns; created_by is who wrote it, so
  -- deleting a user keeps what they shared.
  owner_kind           text NOT NULL DEFAULT 'user' CHECK (owner_kind IN ('user', 'group', 'agent', 'tenant')),
  user_id              uuid,
  owner_agent          text NOT NULL DEFAULT '' CHECK ((owner_agent = '') OR (owner_agent ~ '^[a-z][a-z0-9-]{1,31}$')),
  owner_group          text,
  created_by           uuid,
  name                 text NOT NULL,
  version              integer NOT NULL DEFAULT 1 CHECK (version >= 1),
  goal                 text NOT NULL,
  steps                jsonb NOT NULL CHECK (jsonb_typeof(steps) = 'array'),
  preconditions        jsonb NOT NULL DEFAULT '[]'::jsonb,
  success_criteria     jsonb NOT NULL DEFAULT '[]'::jsonb,
  status               text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'shadow', 'active', 'deprecated')),
  embedding            vector(1024),
  embedding_model      text,
  embed_attempts       integer NOT NULL DEFAULT 0,
  embed_after          timestamptz,
  source_event_ids     uuid[] NOT NULL DEFAULT '{}',
  created_at           timestamptz NOT NULL DEFAULT now(),
  updated_at           timestamptz NOT NULL DEFAULT now(),
  guards               text[] NOT NULL DEFAULT '{}' CHECK (cardinality(guards) <= 32),
  branches             text[] NOT NULL DEFAULT '{}' CHECK (cardinality(branches) <= 64),
  domains              text[] NOT NULL DEFAULT '{}' CHECK (cardinality(domains) <= 16),
  agents               text[] NOT NULL DEFAULT '{}' CHECK (cardinality(agents) <= 16),
  shadow_runs          integer NOT NULL DEFAULT 0 CHECK (shadow_runs >= 0),
  shadow_successes     integer NOT NULL DEFAULT 0 CHECK (shadow_successes >= 0),
  shadow_success_rate  double precision NOT NULL DEFAULT 0 CHECK ((shadow_success_rate >= 0) AND (shadow_success_rate <= 1)),
  UNIQUE NULLS NOT DISTINCT (tenant_id, owner_kind, user_id, owner_agent, owner_group, name, version),
  CHECK ((owner_kind = 'user') = (user_id IS NOT NULL)),
  CHECK ((owner_kind = 'agent') = (owner_agent <> '')),
  CHECK ((owner_kind = 'group') = (owner_group IS NOT NULL)),
  FOREIGN KEY (tenant_id, owner_group) REFERENCES onemem.groups(tenant_id, ref) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, created_by) REFERENCES onemem.users(tenant_id, id) ON DELETE SET NULL (created_by),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE,
  CONSTRAINT procedures_shadow_counts CHECK (shadow_successes <= shadow_runs)
);
CREATE INDEX procedures_active_idx ON onemem.procedures (tenant_id, user_id, status, name);
CREATE INDEX procedures_agents_idx ON onemem.procedures USING gin (agents);
CREATE INDEX procedures_body_fts_idx ON onemem.procedures USING gin (to_tsvector('simple', ((((name || ' ') || goal) || ' ') || (steps)::text)));
CREATE INDEX procedures_domains_idx ON onemem.procedures USING gin (domains);
CREATE UNIQUE INDEX procedures_one_active_idx ON onemem.procedures (tenant_id, owner_kind, user_id, owner_agent, owner_group, name) NULLS NOT DISTINCT WHERE (status = 'active');
CREATE INDEX procedures_shared_idx ON onemem.procedures (tenant_id, status, name) WHERE (user_id IS NULL);

CREATE TABLE onemem.procedure_runs (
  id            uuid PRIMARY KEY,
  tenant_id     uuid NOT NULL,
  user_id       uuid NOT NULL,
  procedure_id  uuid NOT NULL,
  session_id    uuid,
  status        text NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'succeeded', 'failed', 'abandoned')),
  outcome       jsonb,
  event_ids     uuid[] NOT NULL DEFAULT '{}',
  started_at    timestamptz NOT NULL DEFAULT now(),
  finished_at   timestamptz,
  FOREIGN KEY (procedure_id) REFERENCES onemem.procedures(id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, session_id) REFERENCES onemem.sessions(tenant_id, id) ON DELETE SET NULL (session_id),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX procedure_runs_proc_idx ON onemem.procedure_runs (tenant_id, procedure_id, started_at DESC);

-- ---------------------------------------------------------------------------
-- 4. Extraction and consolidation
-- ---------------------------------------------------------------------------

-- Proposals wait here until a policy or a curator accepts them.
CREATE TABLE onemem.memory_candidates (
  id                uuid PRIMARY KEY,
  tenant_id         uuid NOT NULL,
  user_id           uuid NOT NULL,
  session_id        uuid,
  source_event_ids  uuid[] NOT NULL DEFAULT '{}',
  proposed_kind     text NOT NULL,
  payload           jsonb NOT NULL,
  confidence        double precision NOT NULL DEFAULT 0.5 CHECK ((confidence >= 0) AND (confidence <= 1)),
  dedupe_key        text NOT NULL,
  status            text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'accepted', 'rejected', 'merged')),
  created_at        timestamptz NOT NULL DEFAULT now(),
  reviewed_at       timestamptz,
  prompt_version    text,
  model             text,
  attempts          integer NOT NULL DEFAULT 0,
  updated_at        timestamptz NOT NULL DEFAULT now(),
  FOREIGN KEY (tenant_id, session_id) REFERENCES onemem.sessions(tenant_id, id) ON DELETE SET NULL (session_id),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX candidates_pending_uq ON onemem.memory_candidates (tenant_id, user_id, dedupe_key) WHERE (status = 'pending');
CREATE INDEX candidates_dedupe_idx ON onemem.memory_candidates (tenant_id, user_id, dedupe_key);
CREATE INDEX candidates_source_events_idx ON onemem.memory_candidates USING gin (source_event_ids);
CREATE INDEX candidates_review_idx ON onemem.memory_candidates (tenant_id, status, created_at);
CREATE INDEX candidates_user_status_idx ON onemem.memory_candidates (tenant_id, user_id, status, created_at DESC);

-- At most one open job per (tenant, user, kind).
CREATE TABLE onemem.consolidation_jobs (
  id               uuid PRIMARY KEY,
  tenant_id        uuid NOT NULL,
  trigger          text NOT NULL CHECK (trigger IN ('turn', 'session_end', 'manual', 'scheduled')),
  window_start     timestamptz,
  window_end       timestamptz,
  status           text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
  stats            jsonb NOT NULL DEFAULT '{}'::jsonb,
  error            text,
  started_at       timestamptz,
  finished_at      timestamptz,
  created_at       timestamptz NOT NULL DEFAULT now(),
  user_id          uuid NOT NULL,
  kind             text NOT NULL DEFAULT 'extract' CHECK (kind IN ('extract', 'consolidate')),
  session_id       uuid,
  lease_owner      text,
  lease_until      timestamptz,
  attempts         integer NOT NULL DEFAULT 0,
  next_attempt_at  timestamptz,
  CONSTRAINT consolidation_jobs_user_fk FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX consolidation_jobs_claim_idx ON onemem.consolidation_jobs (kind, status, lease_until);
CREATE UNIQUE INDEX consolidation_jobs_open_uq ON onemem.consolidation_jobs (tenant_id, user_id, kind) WHERE (status IN ('queued', 'running'));
CREATE INDEX consolidation_jobs_tenant_idx ON onemem.consolidation_jobs (tenant_id, created_at DESC);

-- A window that the open job cannot absorb is parked here, one row per session, and
-- becomes a job once the user has no open job. NULL bounds mean the whole session.
CREATE TABLE onemem.consolidation_followups (
  tenant_id     uuid NOT NULL,
  user_id       uuid NOT NULL,
  kind          text NOT NULL DEFAULT 'extract' CHECK (kind IN ('extract', 'consolidate')),
  session_id    uuid NOT NULL,
  trigger       text NOT NULL CHECK (trigger IN ('turn', 'session_end', 'manual', 'scheduled')),
  window_start  timestamptz,
  window_end    timestamptz,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, user_id, kind, session_id),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX consolidation_followups_age_idx ON onemem.consolidation_followups (kind, created_at);

-- Daily token budget per capability, charged atomically by take_budget.
CREATE TABLE onemem.model_usage (
  tenant_id   uuid NOT NULL,
  user_id     uuid NOT NULL,
  capability  text NOT NULL,
  day         date NOT NULL,
  tokens      bigint NOT NULL DEFAULT 0 CHECK (tokens >= 0),
  budget      bigint NOT NULL CHECK (budget >= 0),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, user_id, capability, day),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);

-- ---------------------------------------------------------------------------
-- 5. Retrieval
-- ---------------------------------------------------------------------------

-- The embedding model and dimension belong to the deployment, not to a tenant, and
-- change only through "onemem embed init".
CREATE TABLE onemem.index_meta (
  id               text PRIMARY KEY,
  embedding_model  text NOT NULL,
  embedding_dim    integer NOT NULL CHECK (embedding_dim > 0),
  metric           text NOT NULL CHECK (metric IN ('cosine', 'l2', 'ip')),
  schema_version   integer NOT NULL DEFAULT 1 CHECK (schema_version > 0),
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  index_version    bigint NOT NULL DEFAULT 1,
  -- Names this database in cache keys: a disk cache outlives a dropped database.
  instance_id      uuid NOT NULL DEFAULT gen_random_uuid()
);

-- What each recall returned, for the timeline and for measuring quality. Ids and
-- scores only: the question and the content stay out.
CREATE TABLE onemem.recall_traces (
  id                uuid NOT NULL,
  tenant_id         uuid NOT NULL,
  user_id           uuid NOT NULL,
  agent_id          text NOT NULL DEFAULT '',
  session_id        text NOT NULL DEFAULT '',
  -- The caller's ids of the turn that asked, as on events.
  turn_id           text NOT NULL DEFAULT '',
  run_id            text NOT NULL DEFAULT '',
  scope_key         text NOT NULL DEFAULT '',
  kinds             text[] NOT NULL DEFAULT '{}',
  items             jsonb NOT NULL DEFAULT '[]',
  source_event_ids  uuid[] NOT NULL DEFAULT '{}',
  cache             text NOT NULL DEFAULT '',
  policy_version    text NOT NULL DEFAULT '',
  index_version     text NOT NULL DEFAULT '',
  degraded          text[] NOT NULL DEFAULT '{}',
  latency_ms        double precision NOT NULL,
  created_at        timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, id),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX recall_traces_user_idx ON onemem.recall_traces (tenant_id, user_id, id DESC);
CREATE INDEX recall_traces_turn_idx ON onemem.recall_traces (tenant_id, user_id, turn_id, id DESC) WHERE (turn_id <> '');
CREATE INDEX recall_traces_age_idx ON onemem.recall_traces (tenant_id, created_at);

-- One verdict per item; an empty item_id judges the whole answer.
CREATE TABLE onemem.recall_feedback (
  tenant_id   uuid NOT NULL,
  trace_id    uuid NOT NULL,
  user_id     uuid NOT NULL,
  item_id     text NOT NULL DEFAULT '',
  verdict     text NOT NULL CHECK (verdict IN ('useful', 'irrelevant', 'wrong', 'outdated')),
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, trace_id, item_id),
  FOREIGN KEY (tenant_id, trace_id) REFERENCES onemem.recall_traces(tenant_id, id) ON DELETE CASCADE
);

-- ---------------------------------------------------------------------------
-- 6. Governance
-- ---------------------------------------------------------------------------

-- Hash chain per tenant: chain_seq, prev_hash, hash.
CREATE TABLE onemem.audit_log (
  id           bigserial PRIMARY KEY,
  tenant_id    uuid NOT NULL,
  actor_type   text NOT NULL CHECK (actor_type IN ('user', 'agent', 'system')),
  actor_id     text NOT NULL,
  action       text NOT NULL,
  target_type  text,
  target_id    text,
  detail       jsonb,
  created_at   timestamptz NOT NULL DEFAULT now(),
  chain_seq    bigint,
  prev_hash    text,
  hash         text
);
CREATE UNIQUE INDEX audit_log_chain_uq ON onemem.audit_log (tenant_id, chain_seq) WHERE (chain_seq IS NOT NULL);
CREATE INDEX audit_log_tenant_idx ON onemem.audit_log (tenant_id, created_at DESC);

CREATE TABLE onemem.forget_requests (
  id            uuid PRIMARY KEY,
  tenant_id     uuid NOT NULL,
  user_id       uuid NOT NULL,
  scope         text NOT NULL CHECK (scope IN ('event', 'session', 'fact', 'entity', 'query', 'before', 'all')),
  target_id     uuid,
  reason        text,
  status        text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'running', 'done', 'failed')),
  report        jsonb,
  requested_at  timestamptz NOT NULL DEFAULT now(),
  completed_at  timestamptz
);
CREATE INDEX forget_requests_tenant_idx ON onemem.forget_requests (tenant_id, status, requested_at);

-- A retry gets the stored response back; the request hash detects a reused key with
-- a different payload.
CREATE TABLE onemem.idempotency_keys (
  tenant_id        uuid NOT NULL,
  user_id          uuid NOT NULL,
  endpoint         text NOT NULL,
  key              text NOT NULL CHECK ((length(key) >= 1) AND (length(key) <= 255)),
  request_sha256   bytea NOT NULL,
  response_status  integer NOT NULL,
  response_body    text NOT NULL CHECK ((response_body)::jsonb IS NOT NULL),
  created_at       timestamptz NOT NULL DEFAULT now(),
  expires_at       timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, user_id, endpoint, key),
  FOREIGN KEY (tenant_id, user_id) REFERENCES onemem.users(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX idempotency_keys_expiry_idx ON onemem.idempotency_keys (tenant_id, expires_at);

-- Written by the migration runner.
CREATE TABLE onemem.schema_migrations (
  version     integer PRIMARY KEY,
  applied_at  timestamptz NOT NULL DEFAULT now(),
  checksum    text
);

-- Facts still in force. security_invoker keeps the RLS of the base table.
CREATE VIEW onemem.v_active_facts WITH (security_invoker = true) AS
SELECT * FROM onemem.memory_facts WHERE valid_to IS NULL AND tx_to IS NULL;

-- ---------------------------------------------------------------------------
-- 7. Functions
-- ---------------------------------------------------------------------------

-- A duplicate event id is skipped; a sequence number that is not newer raises
-- seq_conflict. The API maps these to 200 and 409.
CREATE FUNCTION onemem.apply_event_seq() RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
  last bigint;
BEGIN
  IF EXISTS (SELECT 1 FROM onemem.events WHERE id = NEW.id) THEN
    RETURN NULL;
  END IF;

  SELECT s.last_seq INTO last
    FROM onemem.sessions s
   WHERE s.tenant_id = NEW.tenant_id AND s.id = NEW.session_id
   FOR UPDATE;

  IF NOT FOUND THEN
    RAISE EXCEPTION 'unknown_session' USING ERRCODE = '23503';
  END IF;
  IF NEW.seq <= last THEN
    RAISE EXCEPTION 'seq_conflict' USING ERRCODE = '23505';
  END IF;

  -- A session that goes on after its end is active again. The server's own
  -- summary is not a sign of life.
  UPDATE onemem.sessions
     SET last_seq = NEW.seq, updated_at = now(),
         status = CASE NEW.kind WHEN 'session_end' THEN 'ended' WHEN 'compaction' THEN status ELSE 'active' END,
         ended_at = CASE NEW.kind WHEN 'session_end' THEN NEW.ts WHEN 'compaction' THEN ended_at END
   WHERE tenant_id = NEW.tenant_id AND id = NEW.session_id;

  RETURN NEW;
END;
$$;

-- Identity resolvers. They run as the owner because no tenant is known yet.
CREATE FUNCTION onemem.resolve_tenant_slug(p_slug text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  SELECT id FROM onemem.tenants WHERE slug = p_slug AND disabled_at IS NULL
$$;

CREATE FUNCTION onemem.resolve_user_ref(p_tenant uuid, p_ref text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  SELECT id FROM onemem.users
   WHERE tenant_id = p_tenant AND external_ref = p_ref AND disabled_at IS NULL
$$;

CREATE FUNCTION onemem.resolve_links(p_issuer text, p_tenant_ext text, p_sub text) RETURNS TABLE(tenant_id uuid, user_id uuid, tenant_disabled boolean, user_disabled boolean)
LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  SELECT tl.tenant_id, ul.user_id,
         (t.disabled_at IS NOT NULL), (u.disabled_at IS NOT NULL)
    FROM onemem.tenant_links tl
    JOIN onemem.tenants t ON t.id = tl.tenant_id
    JOIN onemem.user_links ul
      ON ul.tenant_id = t.id AND ul.issuer = tl.issuer AND ul.external_id = p_sub
    JOIN onemem.users u ON u.id = ul.user_id
   WHERE tl.issuer = p_issuer AND tl.external_id = p_tenant_ext
$$;

CREATE FUNCTION onemem.resolve_token(p_prefix text, p_hash bytea) RETURNS TABLE(token_id uuid, tenant_id uuid, user_id uuid, token_hash bytea, scopes text[], expires_at timestamptz, revoked_at timestamptz, tenant_disabled boolean, user_disabled boolean)
LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  SELECT tok.id, tok.tenant_id, tok.user_id, tok.token_hash, tok.scopes,
         tok.expires_at, tok.revoked_at,
         (t.disabled_at IS NOT NULL), (u.disabled_at IS NOT NULL)
    FROM onemem.api_tokens tok
    JOIN onemem.tenants t ON t.id = tok.tenant_id
    JOIN onemem.users u ON u.id = tok.user_id
   WHERE tok.prefix = p_prefix
$$;

CREATE FUNCTION onemem.touch_token(p_id uuid) RETURNS void
LANGUAGE sql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  UPDATE onemem.api_tokens SET last_used_at = now() WHERE id = p_id
$$;

-- external_ref is namespaced by issuer, so two issuers with the same subject never
-- share a user. A disabled user is linked but never re-enabled.
CREATE FUNCTION onemem.jit_provision(p_issuer text, p_tenant_ext text, p_sub text, p_tenant_id uuid, p_user_id uuid, p_slug text, p_name text) RETURNS TABLE(out_tenant uuid, out_user uuid)
LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'onemem', 'public'
AS $$
DECLARE
  v_tenant uuid;
  v_user uuid;
  v_ref text := p_issuer || '#' || p_sub;
BEGIN
  IF p_issuer = '' OR p_tenant_ext = '' OR p_sub = '' THEN
    RAISE EXCEPTION 'jit_conflict: missing claim';
  END IF;

  INSERT INTO onemem.tenants (id, slug, name)
    VALUES (p_tenant_id, p_slug, p_name)
    ON CONFLICT (slug) DO NOTHING;
  SELECT id INTO v_tenant FROM onemem.tenants WHERE slug = p_slug;

  INSERT INTO onemem.tenant_links (issuer, external_id, tenant_id)
    VALUES (p_issuer, p_tenant_ext, v_tenant)
    ON CONFLICT (issuer, external_id) DO NOTHING;
  SELECT tenant_id INTO v_tenant
    FROM onemem.tenant_links
   WHERE issuer = p_issuer AND external_id = p_tenant_ext;

  INSERT INTO onemem.users (id, tenant_id, external_ref, display_name)
    VALUES (p_user_id, v_tenant, v_ref, p_sub)
    ON CONFLICT (tenant_id, external_ref) WHERE external_ref IS NOT NULL DO NOTHING;
  SELECT id INTO v_user
    FROM onemem.users
   WHERE tenant_id = v_tenant AND external_ref = v_ref;

  INSERT INTO onemem.user_links (tenant_id, issuer, external_id, user_id)
    VALUES (v_tenant, p_issuer, p_sub, v_user)
    ON CONFLICT (tenant_id, issuer, external_id) DO NOTHING;

  RETURN QUERY SELECT v_tenant, v_user;
END;
$$;

-- The user a login with this subject resolves to.
CREATE FUNCTION onemem.scim_linked_user(p_tenant uuid, p_issuer text, p_external_id text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  SELECT user_id FROM onemem.user_links
   WHERE tenant_id = p_tenant AND issuer = p_issuer AND external_id = p_external_id
$$;

-- The only write path of SCIM into user_links. An existing link is a unique
-- violation: skipping it would leave the new user without a login.
CREATE FUNCTION onemem.link_scim_user(p_tenant uuid, p_issuer text, p_external_id text, p_user uuid) RETURNS void
LANGUAGE sql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  INSERT INTO onemem.user_links (tenant_id, issuer, external_id, user_id)
  VALUES (p_tenant, p_issuer, p_external_id, p_user);
$$;

-- Queue functions. A worker must not own the schema to find work across tenants, so
-- they return coordinates only; the caller re-enters the tenant and RLS applies.
-- A row whose embedding failed waits until embed_after, so it cannot fill the head
-- of the queue.
CREATE FUNCTION onemem.pending_work(kind text, max_rows integer) RETURNS TABLE(tenant_id text, user_id text, id text)
LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
BEGIN
  IF kind <> 'facts' THEN
    RAISE EXCEPTION 'pending_work: unknown kind %', kind USING ERRCODE = '22023';
  END IF;
  RETURN QUERY
    SELECT f.tenant_id::text, f.user_id::text, f.id::text
      FROM onemem.memory_facts f
     WHERE f.embedding IS NULL
       AND f.valid_to IS NULL
       AND f.tx_to IS NULL
       AND (f.embed_after IS NULL OR f.embed_after <= now())
     ORDER BY f.created_at
     LIMIT greatest(max_rows, 0);
END $$;

-- user_id is empty for a shared row.
CREATE FUNCTION onemem.pending_registry_work(max_rows integer) RETURNS TABLE(tenant_id text, user_id text, kind text, id text)
LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  SELECT w.tenant_id, w.user_id, w.kind, w.id
    FROM (
      SELECT s.tenant_id::text, coalesce(s.user_id::text, ''), 'skill'::text AS kind, s.id::text, s.created_at
        FROM onemem.skills s
       WHERE s.embedding IS NULL AND s.status <> 'deprecated'
         AND (s.embed_after IS NULL OR s.embed_after <= now())
      UNION ALL
      SELECT p.tenant_id::text, coalesce(p.user_id::text, ''), 'procedure'::text, p.id::text, p.created_at
        FROM onemem.procedures p
       WHERE p.embedding IS NULL AND p.status <> 'deprecated'
         AND (p.embed_after IS NULL OR p.embed_after <= now())
      UNION ALL
      SELECT d.tenant_id::text, d.user_id::text, 'decision'::text, d.id::text, d.created_at
        FROM onemem.decisions d
       WHERE d.embedding IS NULL AND d.status IN ('accepted', 'proposed')
         AND (d.embed_after IS NULL OR d.embed_after <= now())
    ) AS w (tenant_id, user_id, kind, id, created_at)
   ORDER BY w.created_at
   LIMIT greatest(max_rows, 0)
$$;

CREATE FUNCTION onemem.extract_backlog_count() RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  SELECT (SELECT count(*) FROM onemem.memory_candidates WHERE status = 'pending')
       + (SELECT count(*) FROM onemem.consolidation_jobs WHERE status IN ('queued', 'running'))
$$;

-- In order: an expired lease at p_max_attempts fails for good; the oldest follow-up
-- of every user without an open job becomes a job; due jobs are leased with
-- FOR UPDATE SKIP LOCKED.
CREATE FUNCTION onemem.claim_jobs(p_kind text, p_limit integer, p_lease_seconds integer, p_owner text, p_max_attempts integer) RETURNS TABLE(job_id uuid, tenant_id uuid, user_id uuid)
LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
BEGIN
  IF p_kind NOT IN ('extract', 'consolidate') THEN
    RAISE EXCEPTION 'claim_jobs: unknown kind %', p_kind USING ERRCODE = '22023';
  END IF;
  IF p_owner IS NULL OR p_owner = '' THEN
    RAISE EXCEPTION 'claim_jobs: owner is required' USING ERRCODE = '22023';
  END IF;

  UPDATE onemem.consolidation_jobs j
     SET status      = 'failed',
         error       = coalesce(j.error || '; ', '') || 'lease expired after ' || j.attempts || ' attempts',
         lease_owner = NULL,
         lease_until = NULL,
         finished_at = now()
   WHERE j.kind = p_kind
     AND j.status = 'running'
     AND j.lease_until IS NOT NULL
     AND j.lease_until < now()
     AND j.attempts >= greatest(p_max_attempts, 1);

  WITH candidates AS (
    SELECT DISTINCT ON (f.tenant_id, f.user_id)
           f.tenant_id, f.user_id, f.kind, f.session_id, f.trigger,
           f.window_start, f.window_end, f.updated_at
      FROM onemem.consolidation_followups f
     WHERE f.kind = p_kind
       AND NOT EXISTS (
             SELECT 1 FROM onemem.consolidation_jobs j
              WHERE j.tenant_id = f.tenant_id AND j.user_id = f.user_id
                AND j.kind = f.kind AND j.status IN ('queued', 'running'))
     ORDER BY f.tenant_id, f.user_id, f.created_at
     LIMIT 1000
  ), promoted AS (
    INSERT INTO onemem.consolidation_jobs
      (id, tenant_id, user_id, kind, trigger, session_id, window_start, window_end)
    SELECT gen_random_uuid(), c.tenant_id, c.user_id, c.kind, c.trigger, c.session_id,
           c.window_start, c.window_end
      FROM candidates c
    ON CONFLICT DO NOTHING
    RETURNING consolidation_jobs.tenant_id, consolidation_jobs.user_id,
              consolidation_jobs.kind, consolidation_jobs.session_id
  )
  DELETE FROM onemem.consolidation_followups f
   USING promoted p, candidates c
   WHERE f.tenant_id = p.tenant_id AND f.user_id = p.user_id
     AND f.kind = p.kind AND f.session_id = p.session_id
     AND c.tenant_id = p.tenant_id AND c.user_id = p.user_id
     AND c.session_id = p.session_id
     AND f.updated_at = c.updated_at;

  RETURN QUERY
  WITH claimable AS (
    SELECT j.id
      FROM onemem.consolidation_jobs j
     WHERE j.kind = p_kind
       AND ((j.status = 'queued'
             AND (j.next_attempt_at IS NULL OR j.next_attempt_at <= now()))
            OR (j.status = 'running'
                AND j.lease_until IS NOT NULL
                AND j.lease_until < now()
                AND j.attempts < greatest(p_max_attempts, 1)))
     ORDER BY j.created_at
     FOR UPDATE SKIP LOCKED
     LIMIT greatest(p_limit, 0)
  ), leased AS (
    UPDATE onemem.consolidation_jobs j
       SET status      = 'running',
           lease_owner = p_owner,
           lease_until = now() + make_interval(secs => greatest(p_lease_seconds, 1)),
           attempts    = j.attempts + 1,
           started_at  = coalesce(j.started_at, now())
      FROM claimable c
     WHERE j.id = c.id
    RETURNING j.id, j.tenant_id, j.user_id
  )
  SELECT l.id, l.tenant_id, l.user_id FROM leased l;
END $$;

CREATE FUNCTION onemem.take_budget(p_tenant uuid, p_user uuid, p_capability text, p_day date, p_tokens bigint, p_budget bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
DECLARE
  v_rows integer;
BEGIN
  IF p_tokens < 0 OR p_budget < 0 THEN
    RAISE EXCEPTION 'take_budget: negative amount' USING ERRCODE = '22023';
  END IF;
  IF p_tokens > p_budget THEN
    RETURN false;
  END IF;

  INSERT INTO onemem.model_usage (tenant_id, user_id, capability, day, tokens, budget)
  VALUES (p_tenant, p_user, p_capability, p_day, p_tokens, p_budget)
  ON CONFLICT (tenant_id, user_id, capability, day) DO UPDATE
    SET tokens     = onemem.model_usage.tokens + EXCLUDED.tokens,
        budget     = EXCLUDED.budget,
        updated_at = now()
    WHERE onemem.model_usage.tokens + EXCLUDED.tokens <= EXCLUDED.budget;

  GET DIAGNOSTICS v_rows = ROW_COUNT;
  RETURN v_rows > 0;
END $$;

-- The application role cannot update event payloads. Forget and retention erase them
-- through these two functions, which keep the tenant and user predicate.
CREATE FUNCTION onemem.redact_events(p_tenant uuid, p_user uuid, p_ids uuid[]) RETURNS SETOF uuid
LANGUAGE sql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  UPDATE onemem.events
     SET content = '[REDACTED]',
         content_ref = NULL,
         content_bytes = 0,
         content_sha256 = NULL,
         tool = NULL,
         note = NULL,
         decision = NULL,
         session = NULL,
         extra = '{}'::jsonb,
         compaction = CASE
           WHEN compaction IS NULL THEN NULL
           ELSE jsonb_build_object(
             'phase', compaction->'phase',
             'strategy', compaction->'strategy',
             'generation', compaction->'generation',
             'redacted', true)
         END,
         privacy = coalesce(privacy, '{}'::jsonb) ||
                   jsonb_build_object('redacted', true, 'redacted_at', now())
   WHERE tenant_id = p_tenant
     AND user_id = p_user
     AND id = ANY(p_ids)
  RETURNING id;
$$;

CREATE FUNCTION onemem.tenants_due_for_purge(p_older_than interval, p_limit integer DEFAULT 100) RETURNS TABLE(tenant_id uuid)
LANGUAGE sql SECURITY DEFINER
    SET search_path TO 'onemem', 'pg_temp'
AS $$
  SELECT DISTINCT f.tenant_id
  FROM onemem.memory_facts f
  WHERE f.privacy->>'retention_class' = 'short'
    AND f.created_at < now() - p_older_than
    AND f.statement <> '[REDACTED]'
  UNION
  SELECT DISTINCT e.tenant_id
  FROM onemem.events e
  WHERE e.privacy->>'retention_class' = 'short'
    AND e.received_at < now() - p_older_than
    AND e.content IS DISTINCT FROM '[REDACTED]'
  ORDER BY 1
  LIMIT greatest(1, p_limit)
$$;

-- ---------------------------------------------------------------------------
-- 8. Triggers
-- ---------------------------------------------------------------------------
CREATE TRIGGER events_apply_seq BEFORE INSERT ON onemem.events
  FOR EACH ROW EXECUTE FUNCTION onemem.apply_event_seq();

DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['agents', 'entities', 'memory_facts', 'procedures', 'sessions', 'skills', 'tenant_policies', 'tenants', 'users']
  LOOP
    EXECUTE format('CREATE TRIGGER %I BEFORE UPDATE ON onemem.%I
                    FOR EACH ROW EXECUTE FUNCTION onemem.touch_updated_at()', t || '_touch', t);
  END LOOP;
END $$;

-- ---------------------------------------------------------------------------
-- 9. Row-level security
-- ---------------------------------------------------------------------------
-- FORCE applies the policies to the table owner too. The definer functions and the
-- administration commands run as the owner and work across tenants, so the owner
-- gets a policy of its own. It is granted to onemem_owner and not to the owner's
-- login, whose name differs between a database and its restored copy.
DO $$
DECLARE t text;
BEGIN
  -- Every table with a tenant_id is isolated, so a new table cannot be forgotten.
  FOR t IN
    SELECT c.relname FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
     WHERE c.relnamespace = 'onemem'::regnamespace AND c.relkind = 'r'
       AND a.attname = 'tenant_id' AND NOT a.attisdropped
       AND c.relname NOT IN ('tenant_links', 'user_links', 'api_tokens')
  LOOP
    EXECUTE format('ALTER TABLE onemem.%I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE onemem.%I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY tenant_isolation ON onemem.%I
                    USING (tenant_id = onemem.current_tenant())
                    WITH CHECK (tenant_id = onemem.current_tenant())', t);
    EXECUTE format('CREATE POLICY owner_access ON onemem.%I TO onemem_owner
                    USING (true) WITH CHECK (true)', t);
  END LOOP;
END $$;

ALTER TABLE onemem.tenants ENABLE ROW LEVEL SECURITY;
ALTER TABLE onemem.tenants FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON onemem.tenants
  USING (id = onemem.current_tenant())
  WITH CHECK (id = onemem.current_tenant());
CREATE POLICY owner_access ON onemem.tenants TO onemem_owner USING (true) WITH CHECK (true);

-- No policy and no grant: only the owner reads these. RLS is not forced, because
-- that would also hide the rows from the resolver functions.
ALTER TABLE onemem.tenant_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE onemem.user_links   ENABLE ROW LEVEL SECURITY;
ALTER TABLE onemem.api_tokens   ENABLE ROW LEVEL SECURITY;

-- ---------------------------------------------------------------------------
-- 10. Privileges
-- ---------------------------------------------------------------------------
GRANT USAGE ON SCHEMA onemem TO onemem_app, onemem_readonly;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA onemem TO onemem_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA onemem TO onemem_app;
GRANT SELECT ON ALL TABLES IN SCHEMA onemem TO onemem_readonly;
-- There are no default privileges: a dump would name the owner's login in them, and
-- a later migration has to say what the application may do with its table.

REVOKE ALL ON onemem.tenant_links, onemem.user_links, onemem.api_tokens FROM onemem_app;
-- The server checks these two at startup; only the owner changes them.
REVOKE INSERT, UPDATE, DELETE ON onemem.schema_migrations, onemem.index_meta FROM onemem_app;
-- Membership is access, so only an administrator changes it. The server may record
-- a group that a credential vouched for.
REVOKE INSERT, UPDATE, DELETE ON onemem.group_members FROM onemem_app;
REVOKE UPDATE, DELETE ON onemem.groups FROM onemem_app;

-- Append-only: history is never edited; only onemem.redact_events clears it. A row
-- lock needs the UPDATE privilege on some column, and forget locks the events it
-- redacts.
REVOKE UPDATE, DELETE ON onemem.events, onemem.audit_log FROM onemem_app;
GRANT UPDATE (privacy) ON onemem.events TO onemem_app;

-- PostgreSQL grants EXECUTE to PUBLIC by default. The definer functions cross the
-- tenant boundary, so only the application role may call them.
REVOKE ALL ON ALL FUNCTIONS IN SCHEMA onemem FROM PUBLIC;
GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA onemem TO onemem_app;
GRANT EXECUTE ON FUNCTION onemem.current_tenant(), onemem.touch_updated_at(), onemem.apply_event_seq() TO PUBLIC;

-- ---------------------------------------------------------------------------
-- 11. Seed
-- ---------------------------------------------------------------------------
INSERT INTO onemem.index_meta (id, embedding_model, embedding_dim, metric)
VALUES ('default', 'text-embedding-3-small', 1024, 'cosine');

-- The identity of the single-user "embedded" mode.
INSERT INTO onemem.tenants (id, slug, name)
VALUES ('00000000-0000-0000-0000-000000000001', 'local', 'Local');
INSERT INTO onemem.users (id, tenant_id, external_ref, display_name)
VALUES ('0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02',
        '00000000-0000-0000-0000-000000000001', 'local', 'Local User');
