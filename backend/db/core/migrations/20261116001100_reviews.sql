-- core database · reviews module

-- =============================================================================
-- reviews — star ratings after a completed booking (both directions).
-- =============================================================================

CREATE TABLE reviews.ratings (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    booking_id           uuid        NOT NULL,                    -- ref: trips.bookings
    rater_user_id        uuid        NOT NULL,                    -- ref: identity.users
    ratee_user_id        uuid        NOT NULL,                    -- ref: identity.users
    ratee_role           text        NOT NULL,
    stars                smallint    NOT NULL,
    comment              text,
    status               text        NOT NULL DEFAULT 'PUBLISHED',
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT ratings_once_key UNIQUE (booking_id, rater_user_id),
    CONSTRAINT ratings_role_chk CHECK (ratee_role IN ('DRIVER', 'CUSTOMER')),
    CONSTRAINT ratings_stars_chk CHECK (stars BETWEEN 1 AND 5),
    CONSTRAINT ratings_self_chk CHECK (rater_user_id <> ratee_user_id),
    CONSTRAINT ratings_status_chk CHECK (status IN ('PUBLISHED', 'HIDDEN')),
    CONSTRAINT ratings_comment_chk CHECK (comment IS NULL OR length(comment) <= 1000)
);
COMMENT ON TABLE reviews.ratings IS 'One rating per person per booking. Averages are pushed to profile.*_profiles by event (★ 4.8).';
CREATE INDEX ratings_ratee_idx ON reviews.ratings (ratee_user_id, created_at DESC, id DESC) WHERE status = 'PUBLISHED'; -- reviews list on a driver profile

-- Triggers ------------------------------------------------------------------

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON reviews.ratings FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON reviews.ratings FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
