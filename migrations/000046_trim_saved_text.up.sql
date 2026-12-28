-- Labels, agency tags and names are trimmed when they are saved, so trim the
-- ones saved before that. btrim alone removes only plain spaces: the list is
-- every character strings.TrimSpace removes. A database that isn't UTF-8 can't
-- hold the ones past ASCII as one character, so there they are left out.
UPDATE vehicles AS v
SET label = btrim(v.label, s.chars), agency_tag = btrim(v.agency_tag, s.chars), updated_at = NOW()
FROM (
    SELECT string_agg(chr(c), '') AS chars
    FROM unnest('{9,10,11,12,13,32,133,160,5760,8192,8193,8194,8195,8196,8197,
        8198,8199,8200,8201,8202,8232,8233,8239,8287,12288}'::int[]) AS c
    WHERE c < 128 OR getdatabaseencoding() = 'UTF8'
) AS s
WHERE v.label <> btrim(v.label, s.chars) OR v.agency_tag <> btrim(v.agency_tag, s.chars);

-- A user must have a name, so one with nothing left takes the email address.
UPDATE users AS u
SET name = COALESCE(NULLIF(btrim(u.name, s.chars), ''), u.email)
FROM (
    SELECT string_agg(chr(c), '') AS chars
    FROM unnest('{9,10,11,12,13,32,133,160,5760,8192,8193,8194,8195,8196,8197,
        8198,8199,8200,8201,8202,8232,8233,8239,8287,12288}'::int[]) AS c
    WHERE c < 128 OR getdatabaseencoding() = 'UTF8'
) AS s
WHERE u.name <> btrim(u.name, s.chars) OR u.name = '';
