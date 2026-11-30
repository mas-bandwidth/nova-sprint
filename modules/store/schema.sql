-- The sprint store: layer 1 of nova-sprint v2 (docs/LAYER-1-STORE.md).
-- Idempotent: applying it twice is a no-op. Migrate checks sprint.meta before
-- it runs this, and refuses a store at another schema version. Nothing is
-- ever deleted; a clear increments sprint.epoch and every stream, card, row
-- and judgement carries the epoch it was written in (a cursor is global, as
-- seq is). Every count is 0 or more by a CHECK. Version 2 is the
-- version with the two card kinds (kind with sentinel, of, after, author,
-- base_sha, result, the state done; prior_head, bounces, cost,
-- priced, priority, the result fault; tier, paths, done_when, prose,
-- review, finding, red), row gen, held and reason, the judgements and cursors tables and
-- the events' policy; there is no upgrade path from version 1.

CREATE SCHEMA IF NOT EXISTS sprint;

-- hash is the sha256 of this file as the binary that made the store carries
-- it, comments and blank lines stripped: Migrate sets it on a new store and
-- refuses a store whose hash differs at the same version (a different build
-- of the schema).
CREATE TABLE IF NOT EXISTS sprint.meta (
    id     integer PRIMARY KEY CHECK (id = 1),
    schema integer NOT NULL,
    hash   text    NOT NULL DEFAULT ''
);
INSERT INTO sprint.meta (id, schema) VALUES (1, 2) ON CONFLICT (id) DO NOTHING;
-- Round 22: the last restore into this store, and the sha256 of the dump it
-- loaded (RestoreEnd sets both in the restore's own transaction; null and ''
-- when the store was never restored). Restored reads them, so a retried
-- restore of the same dump can tell the data is already in.
ALTER TABLE sprint.meta ADD COLUMN IF NOT EXISTS restored_at timestamptz,
    ADD COLUMN IF NOT EXISTS restored_digest text NOT NULL DEFAULT '' CHECK (restored_digest ~ '^([0-9a-f]{64})?$');

CREATE TABLE IF NOT EXISTS sprint.epoch (
    id integer PRIMARY KEY CHECK (id = 1),
    n  integer NOT NULL CHECK (n >= 1)
);
INSERT INTO sprint.epoch (id, n) VALUES (1, 1) ON CONFLICT (id) DO NOTHING;
-- Round 22: the sprint's stop lives on the epoch's one row, as the epoch
-- does (a clear keeps it). A stopped sprint moves nothing (Run calls no
-- Tick); the store refuses nothing on it. A store Migrate makes starts
-- stopped with reason 'never started' (pg.go freshStop, in Migrate's
-- transaction); the defaults below are for a store made before that.
ALTER TABLE sprint.epoch ADD COLUMN IF NOT EXISTS stopped boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS stop_reason text NOT NULL DEFAULT '';
-- Round 24: the git identity every commit of the sprint is authored and
-- committed under (a repository's contributor agreement keys off the forge
-- account) lives on the epoch's one row, as the stop does (a clear keeps
-- it); '' and '' is not set. SetIdentity is its one write.
ALTER TABLE sprint.epoch ADD COLUMN IF NOT EXISTS commit_name text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS commit_email text NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS sprint.streams (
    name  text    NOT NULL,
    repo  text    NOT NULL DEFAULT '',
    base  text    NOT NULL DEFAULT '',
    held  boolean NOT NULL DEFAULT false,
    pos   integer NOT NULL DEFAULT 0 CHECK (pos >= 0),
    epoch integer NOT NULL,
    PRIMARY KEY (epoch, name)
);
-- Round 22: a stream's landing settings are stream state (layer 6 read them
-- by scanning the log): how its producers land, and the forge it lands
-- through ('' for none).
ALTER TABLE sprint.streams ADD COLUMN IF NOT EXISTS mode text NOT NULL DEFAULT 'auto' CHECK (mode IN ('auto', 'group', 'hand')),
    ADD COLUMN IF NOT EXISTS forge text NOT NULL DEFAULT '';
-- Round 31: a stream's gates, the commands every card of the stream passes
-- at its finished head beside its own DONE-WHENs ('{}' for none). Added
-- after forge, so a store Migrate upgrades and a new store have the columns
-- in the same order.
ALTER TABLE sprint.streams ADD COLUMN IF NOT EXISTS gates text[] NOT NULL DEFAULT '{}';
ALTER TABLE sprint.streams ADD COLUMN IF NOT EXISTS removed boolean NOT NULL DEFAULT false;
-- removed (round 33, RemoveStream): the coordinator removed a stream no card of the
-- epoch names (Glenn, 2026-11-15). The record stays, as nothing is deleted, but no
-- read shows it and no write but PutStream (which brings it back) takes it, so no
-- card is added to it. Appended last.
-- Round 34: where a stream's producers are landed: '' on main (a merge onto
-- another base is promoted to main), 'base' on the stream's base (a
-- long-lived branch that never merges into main). Added after removed, so a
-- store Migrate upgrades and a new store have the columns in the same order.
ALTER TABLE sprint.streams ADD COLUMN IF NOT EXISTS land text NOT NULL DEFAULT '' CHECK (land IN ('', 'base'));
-- Round 35 (SetStreamIsolation): a stream's trial setting, added after
-- round 34's land. isolation is '' or
-- 'trial' (each work attempt staged a plain tree of its start head in a wall
-- that reaches only the model proxy, collected outside it); referee is one
-- command the bench's worker runs after the DONE-WHENs outside the attempt's
-- wall, with referee_dir (a directory on each bench the attempt never reads)
-- readable; referee_base_red asks it red at the untouched start too;
-- trial_read is the toolchain directories a trial's walls read in place of
-- the bench's --wall-read grants (':'-separated, absolute or ~/).
ALTER TABLE sprint.streams ADD COLUMN IF NOT EXISTS isolation text NOT NULL DEFAULT '' CHECK (isolation IN ('', 'trial')),
    ADD COLUMN IF NOT EXISTS referee text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS referee_dir text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS referee_base_red boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS trial_read text NOT NULL DEFAULT '';

-- A row is sprint state only (round 22): what a worker or kin is (kind,
-- width, tiers, model, harness) is configuration, nova-config's, read
-- through the roster and never copied here.
CREATE TABLE IF NOT EXISTS sprint.rows (
    name    text    NOT NULL,
    state   text    NOT NULL CHECK (state IN ('up', 'down')),
    session text    NOT NULL DEFAULT '',
    role    text    NOT NULL DEFAULT '' CHECK (role IN ('', 'worker', 'coordinator')),
    flaps   integer NOT NULL DEFAULT 0 CHECK (flaps >= 0),
    held    boolean NOT NULL DEFAULT false,
    gen     integer NOT NULL DEFAULT 0 CHECK (gen >= 0),
    reason  text    NOT NULL DEFAULT '',
    epoch   integer NOT NULL,
    PRIMARY KEY (epoch, name)
);

-- Round 22: a store made by round 17's schema (round21Hash, the one every
-- round to 21 carried) has the five configuration columns; Migrate drops
-- them here, in its one transaction, as round 17 added cards.red. DROP
-- COLUMN IF EXISTS is a no-op on a new store and on a second run. tiers is
-- dropped only as round 17's text[]: round 23 adds a text tiers of its own
-- below, which a second Migrate keeps.
ALTER TABLE sprint.rows DROP COLUMN IF EXISTS kind, DROP COLUMN IF EXISTS width,
    DROP COLUMN IF EXISTS model, DROP COLUMN IF EXISTS harness;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'sprint' AND table_name = 'rows'
            AND column_name = 'tiers' AND data_type = 'ARRAY') THEN
        ALTER TABLE sprint.rows DROP COLUMN tiers;
    END IF;
END
$$;
-- and adds the hook's role (worker or coordinator; '' when not hooked).
ALTER TABLE sprint.rows ADD COLUMN IF NOT EXISTS role text NOT NULL DEFAULT ''
    CHECK (role IN ('', 'worker', 'coordinator'));
-- A row hooked before round 22 has a session and no role: it is unhooked
-- (a session and a role are both set or both empty), and hooks again.
UPDATE sprint.rows SET session = '' WHERE role = '' AND session <> '';

-- The worker's heartbeat (round 23, SetRowLoad): its 1-minute load average in
-- hundredths, the cores it was measured over (0: never beaten) and the
-- nova-reserve slots in use and in all; telemetry for the board, read by no
-- rule. tiers is the comma list of model tiers the worker's probe proved it
-- serves (empty: never advertised), cleared when the row's session changes;
-- the roster deals a worker exactly these. Added by ALTER, as cards.model is, so a round-22 store that Migrate
-- upgrades gets them the same way as a new one; IF NOT EXISTS skips a column
-- a store already has.
ALTER TABLE sprint.rows ADD COLUMN IF NOT EXISTS load1_centi integer NOT NULL DEFAULT 0 CHECK (load1_centi >= 0),
    ADD COLUMN IF NOT EXISTS cores integer NOT NULL DEFAULT 0 CHECK (cores >= 0),
    ADD COLUMN IF NOT EXISTS slots_used integer NOT NULL DEFAULT 0 CHECK (slots_used >= 0),
    ADD COLUMN IF NOT EXISTS slots_total integer NOT NULL DEFAULT 0 CHECK (slots_total >= 0),
    ADD COLUMN IF NOT EXISTS tiers text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS cpu_peak_deci integer NOT NULL DEFAULT 0 CHECK (cpu_peak_deci BETWEEN 0 AND 1000);
-- cpu_peak_deci (round 27): the highest CPU busy percent the worker measured over the
-- last 10 seconds before the beat, across all its cores, in tenths of a percent (1000 is
-- every core busy); telemetry for the board, read by no rule. Appended last so a migrated
-- store and a new one list the columns in the same order.
ALTER TABLE sprint.rows ADD COLUMN IF NOT EXISTS version text NOT NULL DEFAULT '';
-- version (round 28): the release of the nova-sprint binary that beat, the one that
-- takes the row's cards ('' when it did not say in this session; cleared with tiers);
-- the tick deals a worker row behind the run's release nothing (defect D3). Appended last.
ALTER TABLE sprint.rows ADD COLUMN IF NOT EXISTS retired boolean NOT NULL DEFAULT false;
-- retired (round 32, RetireRow): nova-config no longer names the row, so it is not in
-- the fleet (Glenn, 2026-11-15). The record stays, since the epoch's consumers still
-- name it as their holder (the foreign key above), but no read shows it and no write
-- but a hook (PutRow, which brings it back) takes it; a clear does not carry it into
-- the next epoch. Appended last.

-- One NOT NULL state column with a CHECK and one holder column with a
-- foreign key: a card is in exactly one state and has at most one holder, by
-- the schema. A producer's or sentinel's "of" is NULL (the empty string in Go,
-- as holder); neither is ever held, and a sentinel has no brief;
-- a consumer's names a card of the same epoch by a foreign key.
CREATE TABLE IF NOT EXISTS sprint.cards (
    id       text    NOT NULL,
    kind     text    NOT NULL CHECK (kind IN ('producer', 'sentinel', 'work', 'read')),
    "of"     text,
    stream   text    NOT NULL,
    state    text    NOT NULL CHECK (state IN ('waiting', 'ready', 'working', 'review', 'merging', 'landed', 'fail', 'done')),
    gen      integer NOT NULL DEFAULT 0 CHECK (gen >= 0),
    attempt  integer NOT NULL DEFAULT 0 CHECK (attempt >= 0),
    score    integer NOT NULL DEFAULT 0 CHECK (score >= 0),
    needs    text[]  NOT NULL DEFAULT '{}',
    after    text[]  NOT NULL DEFAULT '{}',
    holder   text,
    author   text    NOT NULL DEFAULT '',
    branch   text    NOT NULL DEFAULT '',
    base_sha text    NOT NULL DEFAULT '',
    prior_head text  NOT NULL DEFAULT '',
    head     text    NOT NULL DEFAULT '',
    pr       integer NOT NULL DEFAULT 0 CHECK (pr >= 0),
    result   text    NOT NULL DEFAULT '' CHECK (result IN ('', 'ok', 'fix', 'fail', 'fault')),
    bounces  integer NOT NULL DEFAULT 0 CONSTRAINT cards_bounces_min_check CHECK (bounces >= 0),
    cost     bigint  NOT NULL DEFAULT 0 CHECK (cost >= 0),
    priced   boolean NOT NULL DEFAULT false,
    priority text    NOT NULL DEFAULT 'normal' CHECK (priority IN ('low', 'normal', 'high', 'critical', 'blocker')),
    brief    text    NOT NULL DEFAULT '',
    reason   text    NOT NULL DEFAULT '',
    tier     text    NOT NULL CHECK (tier IN ('flash', 'pro', 'heavy', 'frontier')),
    paths    text[]  NOT NULL DEFAULT '{}',
    done_when text[] NOT NULL DEFAULT '{}',
    prose    text    NOT NULL DEFAULT '',
    review   integer NOT NULL DEFAULT 0 CONSTRAINT cards_review_min_check CHECK (review >= 0),
    finding  text    NOT NULL DEFAULT '',
    epoch    integer NOT NULL,
    PRIMARY KEY (epoch, id),
    CONSTRAINT cards_of_check CHECK ((kind IN ('producer', 'sentinel')) = ("of" IS NULL)),
    CONSTRAINT cards_needs_check CHECK (kind IN ('producer', 'sentinel') OR needs = '{}'),
    CONSTRAINT cards_after_check CHECK (kind IN ('producer', 'sentinel') OR after = '{}'),
    CONSTRAINT cards_brief_check CHECK (kind <> 'sentinel' OR brief = ''),
    CONSTRAINT cards_consumer_priority_check CHECK (kind IN ('producer', 'sentinel') OR priority = 'normal'),
    CONSTRAINT cards_holder_check CHECK ((kind IN ('work', 'read')) = (holder IS NOT NULL)),
    CONSTRAINT cards_prior_head_check CHECK (kind = 'work' OR prior_head = ''),
    CONSTRAINT cards_bounces_check CHECK (kind = 'producer' OR bounces = 0),
    CONSTRAINT cards_review_check CHECK (kind IN ('producer', 'read') OR review = 0),
    CONSTRAINT cards_finding_check CHECK (kind IN ('producer', 'work') OR finding = ''),
    CONSTRAINT cards_producer_cost_check CHECK (kind IN ('work', 'read') OR (cost = 0 AND NOT priced)),
    CONSTRAINT cards_producer_result_check CHECK (kind IN ('work', 'read') OR result = ''),
    FOREIGN KEY (epoch, stream) REFERENCES sprint.streams (epoch, name),
    FOREIGN KEY (epoch, holder) REFERENCES sprint.rows (epoch, name),
    FOREIGN KEY (epoch, "of") REFERENCES sprint.cards (epoch, id)
);

-- red (round 17): on a producer, its last read's verdict was red, so a later
-- waiver can require it; false on every other kind. Mutable (SetCardRed), so
-- cards_fixed does not name it. Added by ALTER, not in the CREATE above, so a
-- new store and a round-16 store that Migrate upgrades get the one column the
-- same way: ADD COLUMN IF NOT EXISTS is a no-op once it is there.
ALTER TABLE sprint.cards ADD COLUMN IF NOT EXISTS red boolean NOT NULL DEFAULT false
    CONSTRAINT cards_red_check CHECK (kind = 'producer' OR NOT red);

-- usage (round 25): on a consumer, its run's usage record, the words of
-- package usage (tokens by class, model, billing, the harness's charged
-- dollars, why it is unpriced) beside cost and priced; '' on every other
-- kind. Added by ALTER as red was, so a store Migrate upgrades and a new
-- store get the one column the same way. It comes before model: the live
-- store (round 25's) has red, usage, and Migrate appends model after them,
-- so a new store's columns are in the same order and a positional dump
-- (pg_dump --inserts, verbs/pg_backup.go) loads into either.
ALTER TABLE sprint.cards ADD COLUMN IF NOT EXISTS usage text NOT NULL DEFAULT ''
    CONSTRAINT cards_usage_check CHECK (kind IN ('work', 'read') OR usage = '');

-- model (round 23): on a consumer, the model the deal named for it (the
-- policy's bench model for its tier, or a friend's own), carried to the take
-- receipt; '' on a producer or sentinel. Fixed at add like holder. Added by
-- ALTER, as red is, so a round-22 store that Migrate upgrades gets it the
-- same way as a new one.
ALTER TABLE sprint.cards ADD COLUMN IF NOT EXISTS model text NOT NULL DEFAULT ''
    CONSTRAINT cards_model_check CHECK (kind IN ('work', 'read') OR model = '');

-- bounce_base (round 30): on a producer, its bounces at its last unhold, so
-- the bounce limit counts only the bounces since (an unhold is a fresh
-- budget); bounces stays the whole count. 0 on every other kind. Added by
-- ALTER after model, so a store Migrate upgrades and a new store have the
-- columns in the same order.
ALTER TABLE sprint.cards ADD COLUMN IF NOT EXISTS bounce_base integer NOT NULL DEFAULT 0
    CONSTRAINT cards_bounce_base_check CHECK (bounce_base >= 0 AND (kind = 'producer' OR bounce_base = 0));

-- Round 29: blocked is no card state (Glenn, 2026-11-07: "waiting is where
-- stuff goes where it's having problems"). A held card, or one a missing
-- route stopped, is waiting with its reason, which the deal refuses. The
-- state's CHECK is replaced NOT VALID, so a store made before this round
-- takes it with blocked rows still in it; Migrate (pg.go migrateBlocked)
-- then moves every blocked card to waiting, its reason kept (the current
-- epoch's through one logged op), and validates the CHECK, in its one
-- transaction. On a new store and on a second run it is the same CHECK.
ALTER TABLE sprint.cards DROP CONSTRAINT IF EXISTS cards_state_check;
ALTER TABLE sprint.cards ADD CONSTRAINT cards_state_check
    CHECK (state IN ('waiting', 'ready', 'working', 'review', 'merging', 'landed', 'fail', 'done')) NOT VALID;

-- What a CHECK cannot say: a card's id, epoch, kind, of, stream, holder and
-- tier never change once it is written (there is no write for any of them;
-- Johnny's review 2026-11-06: a working card could drop its holder and keep
-- the slot), nor does a read consumer's review or a work consumer's finding
-- (the producer's at cut), and a consumer's of names a producer of its own stream and tier
-- (the foreign key says only that it names a card). A consumer's attempt is fixed at add
-- too, but a trigger cannot tell the store's own writes from a caller's, so
-- that rule is the store's alone.
CREATE OR REPLACE FUNCTION sprint.cards_fixed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND (NEW.id IS DISTINCT FROM OLD.id OR NEW.epoch IS DISTINCT FROM OLD.epoch OR NEW.kind IS DISTINCT FROM OLD.kind
            OR NEW."of" IS DISTINCT FROM OLD."of" OR NEW.stream IS DISTINCT FROM OLD.stream OR NEW.holder IS DISTINCT FROM OLD.holder OR NEW.tier IS DISTINCT FROM OLD.tier
            OR (OLD.kind = 'read' AND NEW.review IS DISTINCT FROM OLD.review)
            OR (OLD.kind = 'work' AND NEW.finding IS DISTINCT FROM OLD.finding)) THEN
        RAISE EXCEPTION 'card % changes its id, epoch, kind, of, stream, holder, tier, a read''s review or a work''s finding; they are fixed when the card is added', OLD.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'cards_fixed_check';
    END IF;
    IF NEW."of" IS NOT NULL AND NOT EXISTS (SELECT 1 FROM sprint.cards c WHERE c.epoch = NEW.epoch AND c.id = NEW."of" AND c.kind = 'producer') THEN
        RAISE EXCEPTION 'card % is a consumer of %, which is not a producer', NEW.id, NEW."of"
            USING ERRCODE = 'check_violation', CONSTRAINT = 'cards_of_producer_check';
    END IF;
    IF NEW."of" IS NOT NULL AND NOT EXISTS (SELECT 1 FROM sprint.cards c WHERE c.epoch = NEW.epoch AND c.id = NEW."of" AND c.tier = NEW.tier) THEN
        RAISE EXCEPTION 'card % is not of its producer %''s tier', NEW.id, NEW."of"
            USING ERRCODE = 'check_violation', CONSTRAINT = 'cards_consumer_tier_check';
    END IF;
    IF NEW."of" IS NOT NULL AND NOT EXISTS (SELECT 1 FROM sprint.cards c WHERE c.epoch = NEW.epoch AND c.id = NEW."of" AND c.stream = NEW.stream) THEN
        RAISE EXCEPTION 'card % is not in its producer %''s stream', NEW.id, NEW."of"
            USING ERRCODE = 'check_violation', CONSTRAINT = 'cards_consumer_stream_check';
    END IF;
    RETURN NEW;
END
$$;
CREATE OR REPLACE TRIGGER cards_fixed BEFORE INSERT OR UPDATE ON sprint.cards
    FOR EACH ROW EXECUTE FUNCTION sprint.cards_fixed();

-- The indexes beyond the primary keys, one per store query that would
-- otherwise scan every card of the epoch (the load test, store round 15):
--   cards_working: working cards per holder, the readers' per-row working
--     counts (the dashboard's).
-- Round 22 dropped cards_live: it served the store's tier check, which left
-- with the row's tiers (the deal guards check tiers against the roster).
-- Every other store read is by the primary key (epoch, id or name) or a
-- prefix of it (a snapshot's whole epoch), and the foreign keys and the
-- cards_fixed lookups go to a primary key, so nothing else is indexed: an
-- index serves no store query costs every card write. Events are read by seq
-- (primary key) and op (unique), never by epoch.
CREATE INDEX IF NOT EXISTS cards_working ON sprint.cards (epoch, holder) WHERE state = 'working';
DROP INDEX IF EXISTS sprint.cards_live;

-- A stream's, row's or judgement's key (TG_ARGV[0]) and epoch never change:
-- an update that moved one would move its history with it.
CREATE OR REPLACE FUNCTION sprint.key_fixed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF to_jsonb(NEW)->TG_ARGV[0] IS DISTINCT FROM to_jsonb(OLD)->TG_ARGV[0] OR NEW.epoch IS DISTINCT FROM OLD.epoch THEN
        RAISE EXCEPTION '% % changes its % or epoch; they are fixed when it is added', TG_TABLE_NAME, to_jsonb(OLD)->>TG_ARGV[0], TG_ARGV[0]
            USING ERRCODE = 'check_violation', CONSTRAINT = TG_TABLE_NAME || '_key_fixed_check';
    END IF;
    RETURN NEW;
END
$$;
CREATE OR REPLACE TRIGGER streams_key_fixed BEFORE UPDATE ON sprint.streams FOR EACH ROW EXECUTE FUNCTION sprint.key_fixed('name');
CREATE OR REPLACE TRIGGER rows_key_fixed BEFORE UPDATE ON sprint.rows FOR EACH ROW EXECUTE FUNCTION sprint.key_fixed('name');

-- Append-only: one row per operation that entered the store, accepted or
-- refused. Writers run one at a time, so seq is commit order with no gaps.
CREATE TABLE IF NOT EXISTS sprint.events (
    seq      bigint      PRIMARY KEY,
    op       text        NOT NULL UNIQUE,
    actor    text        NOT NULL,
    kind     text        NOT NULL,
    accepted boolean     NOT NULL,
    reason   text        NOT NULL DEFAULT '',
    before   jsonb,
    after    jsonb,
    receipt  jsonb       NOT NULL,
    at       timestamptz NOT NULL,
    epoch    integer     NOT NULL,
    policy   integer     NOT NULL DEFAULT 0 -- the active policy version when the op was checked; 0 when none
);

-- The log is append-only: an event is never changed or removed.
CREATE OR REPLACE FUNCTION sprint.events_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'event % is in the log; the log is append-only', OLD.seq
        USING ERRCODE = 'check_violation', CONSTRAINT = 'events_append_only_check';
END
$$;
CREATE OR REPLACE TRIGGER events_append_only BEFORE UPDATE OR DELETE ON sprint.events
    FOR EACH ROW EXECUTE FUNCTION sprint.events_append_only();

-- TRUNCATE fires no row trigger, so the log and the policy versions each
-- refuse it with a statement trigger of their own (no OLD row to name).
CREATE OR REPLACE FUNCTION sprint.no_truncate() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'sprint.% cannot be truncated; its rows are never removed', TG_TABLE_NAME
        USING ERRCODE = 'check_violation', CONSTRAINT = TG_TABLE_NAME || '_no_truncate_check';
END
$$;
CREATE OR REPLACE TRIGGER events_no_truncate BEFORE TRUNCATE ON sprint.events
    FOR EACH STATEMENT EXECUTE FUNCTION sprint.no_truncate();

-- Global, not epoch scoped: a clear keeps the policy. At most one version is
-- active. Filled by layer 5.
CREATE TABLE IF NOT EXISTS sprint.policy (
    version serial      PRIMARY KEY,
    kind    text        NOT NULL CHECK (kind IN ('script', 'data')),
    name    text        NOT NULL,
    body    text        NOT NULL,
    active  boolean     NOT NULL DEFAULT false,
    actor   text        NOT NULL,
    at      timestamptz NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS policy_one_active ON sprint.policy (active) WHERE active;

-- A policy version is immutable once added: only active may change, and a
-- version is never removed (an event names the version it was decided under).
CREATE OR REPLACE FUNCTION sprint.policy_fixed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'policy version % is never removed', OLD.version
            USING ERRCODE = 'check_violation', CONSTRAINT = 'policy_fixed_check';
    END IF;
    IF to_jsonb(NEW) - 'active' IS DISTINCT FROM to_jsonb(OLD) - 'active' THEN
        RAISE EXCEPTION 'policy version % changes more than active; a version is fixed when it is added', OLD.version
            USING ERRCODE = 'check_violation', CONSTRAINT = 'policy_fixed_check';
    END IF;
    RETURN NEW;
END
$$;
CREATE OR REPLACE TRIGGER policy_fixed BEFORE UPDATE OR DELETE ON sprint.policy
    FOR EACH ROW EXECUTE FUNCTION sprint.policy_fixed();
CREATE OR REPLACE TRIGGER policy_no_truncate BEFORE TRUNCATE ON sprint.policy
    FOR EACH STATEMENT EXECUTE FUNCTION sprint.no_truncate();

-- A question owed to a person, stored so it outlives any push (promises 1, 5
-- and 6). No gen: JudgementOpen fences it. Epoch scoped: a clear does not
-- carry it. An open judgement is not closed; a closed one has a closed_at.
CREATE TABLE IF NOT EXISTS sprint.judgements (
    id        text        NOT NULL,
    kind      text        NOT NULL,
    about     text        NOT NULL DEFAULT '',
    question  text        NOT NULL DEFAULT '',
    command   text        NOT NULL DEFAULT '',
    group_key text        NOT NULL DEFAULT '',
    state     text        NOT NULL CHECK (state IN ('open', 'answered', 'expired')),
    deadline  timestamptz,
    answer    text        NOT NULL DEFAULT '',
    actor     text        NOT NULL DEFAULT '',
    opened_at timestamptz NOT NULL,
    closed_at timestamptz,
    epoch     integer     NOT NULL,
    PRIMARY KEY (epoch, id),
    CONSTRAINT judgements_closed_check CHECK ((state = 'open') = (closed_at IS NULL)),
    CONSTRAINT judgements_order_check CHECK (closed_at >= opened_at)
);
CREATE OR REPLACE TRIGGER judgements_key_fixed BEFORE UPDATE ON sprint.judgements FOR EACH ROW EXECUTE FUNCTION sprint.key_fixed('id');

-- A provider's balance as `nova-sprint cost reconcile` read it (round 25):
-- one row per read, never changed or removed, so spend over a window is the
-- balance's fall between two reads, set beside the store's priced API
-- records of that provider over the same window (the events after seq, the
-- store's last seq at the read). Global, as the policy is: a clear keeps it.
-- balance_usd is the exact decimal the provider answered; raw is its answer
-- as read (no secret is ever in it).
CREATE TABLE IF NOT EXISTS sprint.balances (
    id          bigserial   PRIMARY KEY,
    provider    text        NOT NULL CHECK (provider <> ''),
    at          timestamptz NOT NULL,
    seq         bigint      NOT NULL CHECK (seq >= 0),
    balance_usd numeric     NOT NULL CHECK (balance_usd >= 0),
    raw         text        NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS balances_provider_at ON sprint.balances (provider, at);

-- A subscriber's place in the event log (the last seq it read), so a restart
-- resumes where it stopped (promise 6). Global, as seq is: a clear carries
-- it.
CREATE TABLE IF NOT EXISTS sprint.cursors (
    name text   PRIMARY KEY,
    seq  bigint NOT NULL CHECK (seq >= 0)
);
