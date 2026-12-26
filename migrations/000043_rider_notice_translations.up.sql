ALTER TABLE rider_notices
    ADD COLUMN language TEXT NOT NULL DEFAULT '',
    ADD COLUMN translations JSONB NOT NULL DEFAULT '[]',
    ADD CONSTRAINT rider_notice_translations_array CHECK (jsonb_typeof(translations) = 'array');
