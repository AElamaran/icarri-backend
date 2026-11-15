-- core database · cross-cutting trigger functions

-- =============================================================================
-- Cross-cutting functions
-- =============================================================================

-- The user behind the current transaction (null = system job).
CREATE FUNCTION platform.current_actor() RETURNS uuid
LANGUAGE sql STABLE AS $$
    SELECT nullif(current_setting('app.actor_user_id', true), '')::uuid
$$;

-- Fills the standard audit columns on every entity table.
-- created_* are frozen after insert; version increases on every update
-- (optimistic locking: UPDATE … WHERE id = $1 AND version = $2).
CREATE FUNCTION platform.stamp_row() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.created_at := now();
        NEW.created_by := coalesce(platform.current_actor(), NEW.created_by);
        NEW.updated_at := NEW.created_at;
        NEW.updated_by := NEW.created_by;
        NEW.version    := 1;
    ELSE
        NEW.created_at := OLD.created_at;
        NEW.created_by := OLD.created_by;
        NEW.updated_at := now();
        NEW.updated_by := platform.current_actor();
        NEW.version    := OLD.version + 1;
    END IF;
    RETURN NEW;
END $$;

-- Blocks UPDATE / DELETE on append-only tables (histories, logs, consents).
CREATE FUNCTION platform.forbid_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '%.% is append-only; % is not allowed', TG_TABLE_SCHEMA, TG_TABLE_NAME, TG_OP
        USING ERRCODE = 'insufficient_privilege';
END $$;

-- Writes one history row whenever `status` changes, so no code path can
-- change a status without leaving a trace.
-- TG_ARGV[0] = history table, TG_ARGV[1] = its foreign-key column,
-- TG_ARGV[2] = primary-key column of the audited table (default id).
CREATE FUNCTION platform.log_status_change() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    row_key uuid := (to_jsonb(NEW) ->> coalesce(TG_ARGV[2], 'id'))::uuid;
BEGIN
    IF TG_OP = 'INSERT' OR NEW.status IS DISTINCT FROM OLD.status THEN
        EXECUTE format(
            'INSERT INTO %s (%I, from_status, to_status, actor_kind, actor_user_id, reason, trace_id) '
            'VALUES ($1, $2, $3, $4, $5, $6, $7)', TG_ARGV[0], TG_ARGV[1])
        USING row_key,
              CASE WHEN TG_OP = 'UPDATE' THEN OLD.status END,
              NEW.status,
              coalesce(nullif(current_setting('app.actor_kind', true), ''), 'SYSTEM'),
              platform.current_actor(),
              nullif(current_setting('app.change_reason', true), ''),
              nullif(current_setting('app.trace_id', true), '');
    END IF;
    RETURN NEW;
END $$;

-- Replaces secret values (ciphertext, blind indexes, hashes, tokens) before
-- they reach a log.
CREATE FUNCTION platform.redact(j jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
    SELECT jsonb_object_agg(key, CASE WHEN key ~ '(_enc|_bidx|_hash|token|sha256)$'
                                      THEN to_jsonb('[redacted]'::text) ELSE value END)
      FROM jsonb_each(j)
$$;

-- Generic row-level change capture into platform.change_log.
-- TG_ARGV[0] = primary-key column(s), comma separated.
CREATE FUNCTION platform.capture_change() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    old_row jsonb := CASE WHEN TG_OP <> 'INSERT' THEN to_jsonb(OLD) END;
    new_row jsonb := CASE WHEN TG_OP <> 'DELETE' THEN to_jsonb(NEW) END;
    pk      text;
    changed text[];
BEGIN
    SELECT string_agg(coalesce(new_row, old_row) ->> c, ':')
      INTO pk
      FROM unnest(string_to_array(TG_ARGV[0], ',')) AS c;

    IF TG_OP = 'UPDATE' THEN
        SELECT array_agg(n.key ORDER BY n.key)
          INTO changed
          FROM jsonb_each(new_row) AS n
         WHERE n.value IS DISTINCT FROM old_row -> n.key
           AND n.key NOT IN ('updated_at', 'updated_by', 'version');
        IF changed IS NULL THEN
            RETURN NULL;                                   -- nothing but bookkeeping changed
        END IF;
        old_row := (SELECT jsonb_object_agg(key, value) FROM jsonb_each(old_row) WHERE key = ANY (changed));
        new_row := (SELECT jsonb_object_agg(key, value) FROM jsonb_each(new_row) WHERE key = ANY (changed));
    END IF;

    INSERT INTO platform.change_log
        (table_name, row_pk, operation, changed_columns, old_values, new_values,
         actor_kind, actor_user_id, request_id, trace_id)
    VALUES
        (TG_TABLE_SCHEMA || '.' || TG_TABLE_NAME, pk, TG_OP, changed,
         platform.redact(old_row), platform.redact(new_row),
         coalesce(nullif(current_setting('app.actor_kind', true), ''), 'SYSTEM'),
         platform.current_actor(),
         nullif(current_setting('app.request_id', true), ''),
         nullif(current_setting('app.trace_id', true), ''));
    RETURN NULL;
END $$;

-- Creates the monthly partitions <table>_YYYY_MM from the current month to
-- months_ahead months later. Idempotent. Called by the migrations and by the
-- monthly maintenance job, so rows never fall into the DEFAULT partition
-- (integrity checks C11 / P09 alert if they do). Bounds are UTC months.
CREATE FUNCTION platform.ensure_monthly_partitions(parent regclass, months_ahead integer DEFAULT 3)
RETURNS integer
LANGUAGE plpgsql AS $$
DECLARE
    first_month date := date_trunc('month', now() AT TIME ZONE 'GMT')::date;
    part_schema text;
    part_base   text;
    month_start date;
    part_name   text;
    created     integer := 0;
BEGIN
    SELECT n.nspname, c.relname INTO part_schema, part_base
      FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
     WHERE c.oid = parent;
    FOR i IN 0..months_ahead LOOP
        month_start := (first_month + make_interval(months => i))::date;
        part_name := part_base || '_' || to_char(month_start, 'YYYY_MM');
        IF to_regclass(format('%I.%I', part_schema, part_name)) IS NULL THEN
            EXECUTE format('CREATE TABLE %I.%I PARTITION OF %s FOR VALUES FROM (%L) TO (%L)',
                           part_schema, part_name, parent,
                           month_start::text || ' 00:00:00+00',
                           (month_start + interval '1 month')::date::text || ' 00:00:00+00');
            created := created + 1;
        END IF;
    END LOOP;
    RETURN created;
END $$;
REVOKE EXECUTE ON FUNCTION platform.ensure_monthly_partitions(regclass, integer) FROM PUBLIC;
