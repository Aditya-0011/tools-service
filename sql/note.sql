/*
    OutCodes:
        -1: Success

        0: Record exists

        1: Record not found

        2: Db Error

        3: Locked by another editor

        4: Invalid input

        5: Version mismatch

        6: Note limit reached

        7: Storage limit reached

        8: Folder moved into itself

        9: Folder limits exceeded

        10: No vault

        11: Invalid encrypted content

        12: Note is published

        13: Version not found
*/

create table if not exists tools.note (
    id int generated always as identity primary key,
    userId int not null,
    folder varchar(255) not null default '',
    title varchar(120) not null,
    content text compression lz4 not null default '',
    size int not null default 0,
    version int not null default 1,
    lockEditorId uuid constraint chk_tools_note_lock_editor_v7 check (lockEditorId is null or uuid_extract_version(lockEditorId) = 7),
    lockLabel varchar(60),
    lockedAt timestamptz,
    lockExpiresAt timestamptz,
    encrypted boolean not null default false,
    createdAt timestamptz not null default now(),
    updatedAt timestamptz not null default now()
);
create unique index if not exists ux_note_userId_folder_title on tools.note(userId, lower(folder), lower(title));

create table if not exists tools.note_quota (
    userId int primary key,
    maxNotes int not null check (maxNotes > 0),
    maxBytes int not null check (maxBytes > 0),
    maxPublished int not null default 50 check (maxPublished between 0 and 1000),
    updatedAt timestamptz not null default now()
);

create table if not exists tools.published_note (
    noteId int primary key,
    userId int not null,
    publicId uuid not null unique constraint chk_tools_published_note_public_v4 check (uuid_extract_version(publicId) = 4),
    publishedAt timestamptz,
    publishedVersion int,
    createdAt timestamptz not null default now(),
    updatedAt timestamptz not null default now()
);
create index if not exists idx_published_note_userId on tools.published_note(userId);

create table if not exists tools.note_vault (
    userId int primary key,
    kdfSalt varchar(32) not null,
    kdfIterations int not null check (kdfIterations between 100000 and 10000000),
    wrappedKey varchar(128) not null,
    recoverySalt varchar(32) not null,
    recoveryIterations int not null check (recoveryIterations between 10000 and 10000000),
    recoveryWrappedKey varchar(128) not null,
    version int not null default 1,
    createdAt timestamptz not null default now(),
    updatedAt timestamptz not null default now()
);

create table if not exists tools.note_version (
    id int generated always as identity primary key,
    noteId int not null,
    userId int not null,
    content text compression lz4 not null,
    size int not null,
    version int not null,
    nextVersion int not null,
    source varchar(100),
    createdAt timestamptz not null default now()
);
create index if not exists idx_note_version_noteId on tools.note_version(noteId, id desc);
create index if not exists idx_note_version_userId on tools.note_version(userId, id desc);

create or replace function tools.valid_folder(in p_folder varchar)
returns boolean
as $$
    select p_folder = '' or (
        char_length(p_folder) <= 255
        and p_folder !~ '[[:cntrl:]\\]'
        and cardinality(string_to_array(p_folder, '/')) <= 10
        and not exists (
            select 1 from unnest(string_to_array(p_folder, '/')) as s
            where char_length(s) not between 1 and 64 or s in ('.', '..') or s <> btrim(s)
        )
    );
$$ language sql immutable security definer set search_path = '';

create or replace function tools.valid_title(in p_title varchar)
returns boolean
as $$
    select char_length(p_title) between 1 and 120
        and btrim(p_title) <> ''
        and p_title !~ '[/\\[:cntrl:]]';
$$ language sql immutable security definer set search_path = '';

create or replace function tools.in_folder(in p_folder varchar, in p_root varchar)
returns boolean
as $$
    select lower(p_folder) = lower(p_root) or starts_with(lower(p_folder), lower(p_root) || '/');
$$ language sql immutable security definer set search_path = '';

create or replace function tools.move_path(in p_folder varchar, in p_depth int, in p_to varchar)
returns varchar
as $$
    select array_to_string(string_to_array(p_to, '/') || (string_to_array(p_folder, '/'))[p_depth + 1:], '/');
$$ language sql immutable security definer set search_path = '';

create or replace function tools.note_limits(in p_userId int, out maxNotes int, out maxBytes int, out maxPublished int)
as $$
    select coalesce(q.maxNotes, 500), coalesce(q.maxBytes, 52428800), coalesce(q.maxPublished, 50)
    from (select 1) as d
    left join tools.note_quota q on q.userId = p_userId;
$$ language sql stable security definer set search_path = '';

create or replace function tools.note_search_vector(in p_title varchar, in p_content text)
returns tsvector
as $$
begin
    return to_tsvector('pg_catalog.english'::regconfig, p_title || ' ' || left(p_content, 250000));
exception
    when program_limit_exceeded then
        return to_tsvector('pg_catalog.english'::regconfig, p_title || ' ' || left(p_content, 60000));
end;
$$ language plpgsql immutable cost 10000 set search_path = '';

create index if not exists idx_note_search on tools.note
using gin (tools.note_search_vector(title, content)) where not encrypted;

create or replace function tools.add_note_version(
    in p_noteId int,
    in p_userId int,
    in p_content text,
    in p_size int,
    in p_version int,
    in p_source varchar
)
returns void
as $$
begin
    if p_source is not null then
        update tools.note_version nv
        set nextVersion = p_version + 1
        where nv.id = (select max(l.id) from tools.note_version l where l.noteId = p_noteId)
            and nv.source = p_source
            and nv.nextVersion = p_version
            and nv.createdAt > now() - interval '10 minutes';

        if found then
            return;
        end if;
    end if;

    insert into tools.note_version (noteId, userId, content, size, version, nextVersion, source)
    values (p_noteId, p_userId, p_content, p_size, p_version, p_version + 1, p_source);

    delete from tools.note_version nv
    where nv.id in (
        select l.id from tools.note_version l
        where l.noteId = p_noteId
        order by l.id desc
        offset 20
    );

    delete from tools.note_version nv
    using (
        select l.id, sum(l.size) over (order by l.id desc) as total
        from tools.note_version l
        where l.userId = p_userId
    ) as t
    where nv.id = t.id and t.total > 52428800;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.create_note(
    in p_userId int,
    in p_folder varchar,
    in p_title varchar,
    in p_content text,
    in p_encrypted boolean default false,
    out noteId int,
    out noteFolder varchar,
    out noteTitle varchar,
    out noteSize int,
    out noteVersion int,
    out noteCreatedAt timestamptz,
    out noteUpdatedAt timestamptz,
    out noteEncrypted boolean,
    out outcode smallint
)
as $$
declare
    v_size int := octet_length(p_content);
    v_maxNotes int;
    v_maxBytes int;
    v_count int;
    v_bytes bigint;
begin
    if not tools.valid_folder(p_folder) or not tools.valid_title(p_title) or v_size > 1048576 or p_encrypted is null then
        outcode := 4;
        return;
    end if;
    if p_encrypted and not starts_with(p_content, 'fv1.') then
        outcode := 11;
        return;
    end if;

    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    if p_encrypted and not exists (select 1 from tools.note_vault v where v.userId = p_userId) then
        outcode := 10;
        return;
    end if;

    select l.maxNotes, l.maxBytes into v_maxNotes, v_maxBytes from tools.note_limits(p_userId) l;
    select count(*), coalesce(sum(n.size), 0) into v_count, v_bytes from tools.note n where n.userId = p_userId;

    if v_count >= v_maxNotes then
        outcode := 6;
        return;
    end if;
    if v_bytes + v_size > v_maxBytes then
        outcode := 7;
        return;
    end if;

    insert into tools.note as n (userId, folder, title, content, size, encrypted)
    values (p_userId, p_folder, p_title, p_content, v_size, p_encrypted)
    returning n.id, n.folder, n.title, n.size, n.version, n.createdAt, n.updatedAt, n.encrypted
    into noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt, noteEncrypted;

    outcode := -1;
exception
    when unique_violation then
        outcode := 0;
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.save_note(
    in p_id int,
    in p_userId int,
    in p_editor uuid,
    in p_version int,
    in p_content text,
    in p_encrypted boolean default false,
    in p_history boolean default false,
    in p_source varchar default null,
    out noteId int,
    out noteFolder varchar,
    out noteTitle varchar,
    out noteSize int,
    out noteVersion int,
    out noteCreatedAt timestamptz,
    out noteUpdatedAt timestamptz,
    out noteEncrypted boolean,
    out outcode smallint
)
as $$
declare
    v_size int := octet_length(p_content);
    v_editor uuid;
    v_expires timestamptz;
    v_version int;
    v_oldSize int;
    v_oldContent text;
    v_oldEncrypted boolean;
    v_maxBytes int;
    v_bytes bigint;
begin
    if v_size > 1048576 or p_encrypted is null then
        outcode := 4;
        return;
    end if;
    if p_encrypted and not starts_with(p_content, 'fv1.') then
        outcode := 11;
        return;
    end if;

    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    if p_encrypted and not exists (select 1 from tools.note_vault v where v.userId = p_userId) then
        outcode := 10;
        return;
    end if;

    select n.lockEditorId, n.lockExpiresAt, n.version, n.size, n.encrypted, case when p_history then n.content end
    into v_editor, v_expires, v_version, v_oldSize, v_oldEncrypted, v_oldContent
    from tools.note n where n.id = p_id and n.userId = p_userId for update;

    if not found then
        outcode := 1;
        return;
    end if;
    if v_editor is distinct from p_editor or v_expires is null or v_expires <= now() then
        outcode := 3;
        return;
    end if;
    if v_version <> p_version then
        outcode := 5;
        return;
    end if;
    if p_encrypted and exists (
        select 1 from tools.published_note pn where pn.noteId = p_id and pn.publishedAt is not null
    ) then
        outcode := 12;
        return;
    end if;

    if v_size > v_oldSize then
        select l.maxBytes into v_maxBytes from tools.note_limits(p_userId) l;
        select coalesce(sum(n.size), 0) into v_bytes from tools.note n where n.userId = p_userId;
        if v_bytes - v_oldSize + v_size > v_maxBytes then
            outcode := 7;
            return;
        end if;
    end if;

    delete from tools.note_version nv
    where nv.userId = p_userId
        and (nv.createdAt <= now() - interval '30 days' or (p_encrypted and nv.noteId = p_id));

    if p_history and not p_encrypted and not v_oldEncrypted and v_oldContent <> p_content then
        perform tools.add_note_version(p_id, p_userId, v_oldContent, v_oldSize, v_version, coalesce(p_source, ''));
    end if;

    update tools.note n
    set content = p_content,
        size = v_size,
        encrypted = p_encrypted,
        version = n.version + 1,
        updatedAt = now(),
        lockExpiresAt = now() + interval '120 seconds'
    where n.id = p_id
    returning n.id, n.folder, n.title, n.size, n.version, n.createdAt, n.updatedAt, n.encrypted
    into noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt, noteEncrypted;

    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.restore_note(
    in p_id int,
    in p_userId int,
    in p_versionId int,
    in p_version int,
    in p_editor uuid,
    out noteId int,
    out noteFolder varchar,
    out noteTitle varchar,
    out noteSize int,
    out noteVersion int,
    out noteCreatedAt timestamptz,
    out noteUpdatedAt timestamptz,
    out noteEncrypted boolean,
    out outcode smallint
)
as $$
declare
    v_editor uuid;
    v_expires timestamptz;
    v_version int;
    v_oldSize int;
    v_oldContent text;
    v_size int;
    v_content text;
    v_maxBytes int;
    v_bytes bigint;
begin
    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    select n.lockEditorId, n.lockExpiresAt, n.version, n.size, n.content
    into v_editor, v_expires, v_version, v_oldSize, v_oldContent
    from tools.note n where n.id = p_id and n.userId = p_userId and not n.encrypted for update;

    if not found then
        outcode := 1;
        return;
    end if;
    if v_editor is not null and v_expires > now() and v_editor is distinct from p_editor then
        outcode := 3;
        return;
    end if;
    if v_version is distinct from p_version then
        outcode := 5;
        return;
    end if;

    select nv.content, nv.size into v_content, v_size
    from tools.note_version nv
    where nv.id = p_versionId and nv.noteId = p_id and nv.userId = p_userId
        and nv.createdAt > now() - interval '30 days';

    if not found then
        outcode := 13;
        return;
    end if;

    if v_size > v_oldSize then
        select l.maxBytes into v_maxBytes from tools.note_limits(p_userId) l;
        select coalesce(sum(n.size), 0) into v_bytes from tools.note n where n.userId = p_userId;
        if v_bytes - v_oldSize + v_size > v_maxBytes then
            outcode := 7;
            return;
        end if;
    end if;

    if v_content <> v_oldContent then
        perform tools.add_note_version(p_id, p_userId, v_oldContent, v_oldSize, v_version, null);
    end if;

    update tools.note n
    set content = v_content,
        size = v_size,
        version = n.version + 1,
        updatedAt = now()
    where n.id = p_id
    returning n.id, n.folder, n.title, n.size, n.version, n.createdAt, n.updatedAt, n.encrypted
    into noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt, noteEncrypted;

    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.search_notes(
    in p_userId int,
    in p_query varchar,
    in p_typing boolean default false,
    in p_folders varchar[] default '{}'
)
returns table (
    noteId int,
    folder varchar,
    title varchar,
    size int,
    version int,
    createdAt timestamptz,
    updatedAt timestamptz,
    publicId uuid,
    snippet text
)
as $$
declare
    v_needle text := lower(btrim(p_query));
    v_words text[] := array(select w from regexp_split_to_table(btrim(p_query), '\s+') as w where w <> '');
    v_last text;
    v_first text;
    v_patterns text[];
    v_query tsquery;
    v_ids int[];
    v_more int[];
begin
    if cardinality(v_words) = 0 then
        return;
    end if;

    if p_typing then
        v_last := v_words[cardinality(v_words)];
        v_query := plainto_tsquery('pg_catalog.english', array_to_string(v_words[:cardinality(v_words) - 1], ' '))
            && to_tsquery('pg_catalog.english', '''' || replace(replace(v_last, '\', '\\'), '''', '''''') || ''':*');
    else
        v_query := websearch_to_tsquery('pg_catalog.english', p_query);
        v_words := array(
            select btrim(w, '"') from unnest(v_words) as w
            where btrim(w, '"') <> '' and not starts_with(w, '-') and lower(w) <> 'or'
        );
        if querytree(v_query) = 'T' then
            return;
        end if;
    end if;
    v_first := v_words[1];
    v_patterns := array(
        select '%' || replace(replace(replace(w, '\', '\\'), '%', '\%'), '_', '\_') || '%' from unnest(v_words) as w
    );

    v_ids := array(
        select n.id from tools.note n
        where n.userId = p_userId
            and not n.encrypted
            and tools.note_search_vector(n.title, n.content) @@ v_query
            and (cardinality(p_folders) = 0 or exists (
                select 1 from unnest(p_folders) as f where n.folder = f or starts_with(n.folder, f || '/')
            ))
            and not (p_typing and strpos(lower(n.title), v_needle) > 0)
        order by n.title ilike all (v_patterns) desc, n.updatedAt desc, n.id desc
        limit 10
    );

    if cardinality(v_ids) < 10 and cardinality(v_patterns) > 0 then
        v_more := array(
            select n.id from tools.note n
            where n.userId = p_userId
                and not n.encrypted
                and (n.size > 250000 or cardinality(v_ids) = 0)
                and n.id <> all (v_ids)
                and (cardinality(p_folders) = 0 or exists (
                    select 1 from unnest(p_folders) as f where n.folder = f or starts_with(n.folder, f || '/')
                ))
                and not (p_typing and strpos(lower(n.title), v_needle) > 0)
                and n.content ilike all (v_patterns)
            order by n.updatedAt desc, n.id desc
            limit 10 - cardinality(v_ids)
        );
        v_ids := v_ids || v_more;
    end if;

    return query
    select n.id, n.folder, n.title, n.size, n.version, n.createdAt, n.updatedAt, pn.publicId,
        btrim(regexp_replace(case
            when strpos(h.marked, chr(2)) > 0 or p.at = 0 then h.marked
            else substr(n.content, greatest(p.at - 60, 1), least(p.at - 1, 60)) || chr(2)
                || substr(n.content, p.at, char_length(v_first)) || chr(3)
                || substr(n.content, p.at + char_length(v_first), 120)
        end, '\s+', ' ', 'g'))
    from unnest(v_ids) with ordinality as o(id, place)
    join tools.note n on n.id = o.id
    left join tools.published_note pn on pn.noteId = n.id and pn.publishedAt is not null
    cross join lateral (
        select ts_headline('pg_catalog.english', left(n.content, 250000), v_query,
            format('StartSel=%s, StopSel=%s, MaxWords=30, MinWords=15', chr(2), chr(3))) as marked
    ) as h
    cross join lateral (select coalesce(strpos(lower(n.content), lower(v_first)), 0) as at) as p
    order by o.place;
end;
$$ language plpgsql stable security definer set search_path = '';

create or replace function tools.rename_note(
    in p_id int,
    in p_userId int,
    in p_folder varchar,
    in p_title varchar,
    in p_editor uuid,
    out noteId int,
    out noteFolder varchar,
    out noteTitle varchar,
    out noteSize int,
    out noteVersion int,
    out noteCreatedAt timestamptz,
    out noteUpdatedAt timestamptz,
    out noteEncrypted boolean,
    out outcode smallint
)
as $$
declare
    v_editor uuid;
    v_expires timestamptz;
begin
    if not tools.valid_folder(p_folder) or not tools.valid_title(p_title) then
        outcode := 4;
        return;
    end if;

    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    select n.lockEditorId, n.lockExpiresAt into v_editor, v_expires
    from tools.note n where n.id = p_id and n.userId = p_userId for update;

    if not found then
        outcode := 1;
        return;
    end if;
    if v_editor is not null and v_expires > now() and v_editor is distinct from p_editor then
        outcode := 3;
        return;
    end if;

    update tools.note n
    set folder = p_folder,
        title = p_title,
        updatedAt = now()
    where n.id = p_id
    returning n.id, n.folder, n.title, n.size, n.version, n.createdAt, n.updatedAt, n.encrypted
    into noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt, noteEncrypted;

    outcode := -1;
exception
    when unique_violation then
        outcode := 0;
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.delete_note(
    in p_id int,
    in p_userId int,
    in p_editor uuid,
    out publicId uuid,
    out outcode smallint
)
as $$
declare
    v_editor uuid;
    v_expires timestamptz;
begin
    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    select n.lockEditorId, n.lockExpiresAt into v_editor, v_expires
    from tools.note n where n.id = p_id and n.userId = p_userId for update;

    if not found then
        outcode := 1;
        return;
    end if;
    if v_editor is not null and v_expires > now() and v_editor is distinct from p_editor then
        outcode := 3;
        return;
    end if;

    delete from tools.note n where n.id = p_id;
    delete from tools.note_version nv where nv.noteId = p_id;
    delete from tools.published_note pn where pn.noteId = p_id
    returning case when pn.publishedAt is not null then pn.publicId end into publicId;
    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        publicId := null;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.move_folder(
    in p_userId int,
    in p_from varchar,
    in p_to varchar,
    out clashFolder varchar,
    out clashTitle varchar,
    out outcode smallint
)
as $$
declare
    v_depth int := cardinality(string_to_array(p_from, '/'));
    v_ids int[];
    v_new varchar[];
begin
    if p_from = '' or not tools.valid_folder(p_from) or not tools.valid_folder(p_to) then
        outcode := 4;
        return;
    end if;
    if p_to = p_from or starts_with(lower(p_to), lower(p_from) || '/') then
        outcode := 8;
        return;
    end if;

    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    perform 1 from tools.note n
    where n.userId = p_userId and tools.in_folder(n.folder, p_from)
    order by n.id
    for update;

    if not found then
        outcode := 1;
        return;
    end if;

    if exists (
        select 1 from tools.note n
        where n.userId = p_userId and tools.in_folder(n.folder, p_from)
            and not tools.valid_folder(tools.move_path(n.folder, v_depth, p_to))
    ) then
        outcode := 9;
        return;
    end if;

    select o.folder, o.title into clashFolder, clashTitle
    from tools.note m
    join tools.note o
        on o.userId = p_userId
        and lower(o.folder) = lower(tools.move_path(m.folder, v_depth, p_to))
        and lower(o.title) = lower(m.title)
    where m.userId = p_userId
        and tools.in_folder(m.folder, p_from)
        and not tools.in_folder(o.folder, p_from)
    order by o.id
    limit 1;

    if found then
        outcode := 0;
        return;
    end if;

    select array_agg(n.id order by n.id), array_agg(tools.move_path(n.folder, v_depth, p_to) order by n.id)
    into v_ids, v_new
    from tools.note n
    where n.userId = p_userId and tools.in_folder(n.folder, p_from);

    update tools.note n
    set folder = chr(1) || n.id::text
    where n.id = any(v_ids);

    update tools.note n
    set folder = m.folder,
        updatedAt = now()
    from unnest(v_ids, v_new) as m(id, folder)
    where n.id = m.id;

    outcode := -1;
exception
    when unique_violation then
        clashFolder := null;
        clashTitle := null;
        outcode := 0;
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.delete_folder(
    in p_userId int,
    in p_folder varchar,
    out publicIds uuid[],
    out outcode smallint
)
as $$
begin
    if p_folder = '' or not tools.valid_folder(p_folder) then
        outcode := 4;
        return;
    end if;

    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    perform 1 from tools.note n
    where n.userId = p_userId and tools.in_folder(n.folder, p_folder)
    order by n.id
    for update;

    if not found then
        outcode := 1;
        return;
    end if;

    if exists (
        select 1 from tools.note n
        where n.userId = p_userId and tools.in_folder(n.folder, p_folder)
            and n.lockEditorId is not null and n.lockExpiresAt > now()
    ) then
        outcode := 3;
        return;
    end if;

    with removed as (
        delete from tools.published_note pn
        using tools.note n
        where n.id = pn.noteId and n.userId = p_userId and tools.in_folder(n.folder, p_folder)
        returning pn.noteId, pn.publicId, pn.publishedAt
    )
    select coalesce(array_agg(r.publicId order by r.noteId) filter (where r.publishedAt is not null), '{}')
    into publicIds
    from removed r;

    delete from tools.note_version nv
    using tools.note n
    where n.id = nv.noteId and n.userId = p_userId and tools.in_folder(n.folder, p_folder);
    delete from tools.note n where n.userId = p_userId and tools.in_folder(n.folder, p_folder);
    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        publicIds := null;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.lock_note(
    in p_id int,
    in p_userId int,
    in p_editor uuid,
    in p_label varchar,
    in p_takeOver boolean,
    out acquired boolean,
    out holderId uuid,
    out holderLabel varchar,
    out holderLockedAt timestamptz,
    out holderExpiresAt timestamptz,
    out noteVersion int,
    out outcode smallint
)
as $$
begin
    acquired := false;
    if p_editor is null or uuid_extract_version(p_editor) is distinct from 7 or char_length(coalesce(p_label, '')) > 60 then
        outcode := 4;
        return;
    end if;

    select n.lockEditorId, n.lockLabel, n.lockedAt, n.lockExpiresAt, n.version
    into holderId, holderLabel, holderLockedAt, holderExpiresAt, noteVersion
    from tools.note n where n.id = p_id and n.userId = p_userId for update;

    if not found then
        outcode := 1;
        return;
    end if;

    if holderId is not null and holderExpiresAt > now() and holderId <> p_editor and not coalesce(p_takeOver, false) then
        outcode := -1;
        return;
    end if;

    update tools.note n
    set lockEditorId = p_editor,
        lockLabel = coalesce(p_label, ''),
        lockedAt = case when n.lockEditorId = p_editor and n.lockExpiresAt > now() then n.lockedAt else now() end,
        lockExpiresAt = now() + interval '120 seconds'
    where n.id = p_id
    returning n.lockEditorId, n.lockLabel, n.lockedAt, n.lockExpiresAt, n.version
    into holderId, holderLabel, holderLockedAt, holderExpiresAt, noteVersion;

    acquired := true;
    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        acquired := false;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.release_note(
    in p_id int,
    in p_userId int,
    in p_editor uuid,
    out outcode smallint
)
as $$
begin
    update tools.note n
    set lockEditorId = null,
        lockLabel = null,
        lockedAt = null,
        lockExpiresAt = null
    where n.id = p_id and n.userId = p_userId and n.lockEditorId = p_editor;

    if found then
        outcode := -1;
        return;
    end if;

    perform 1 from tools.note n where n.id = p_id and n.userId = p_userId;
    if found then
        outcode := -1;
    else
        outcode := 1;
    end if;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.set_note_quota(
    in p_userId int,
    in p_maxNotes int,
    in p_maxBytes int,
    in p_maxPublished int default null,
    out outcode smallint
)
as $$
begin
    if p_userId is null or p_userId <= 0 or p_maxNotes not between 1 and 100000 or p_maxBytes < 1048576
        or p_maxPublished not between 0 and 1000 then
        outcode := 4;
        return;
    end if;

    insert into tools.note_quota as q (userId, maxNotes, maxBytes, maxPublished)
    values (p_userId, p_maxNotes, p_maxBytes, coalesce(p_maxPublished, 50))
    on conflict (userId) do update
    set maxNotes = excluded.maxNotes,
        maxBytes = excluded.maxBytes,
        maxPublished = coalesce(p_maxPublished, q.maxPublished),
        updatedAt = now();

    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.valid_vault_salt(in p_salt varchar)
returns boolean
as $$
    select coalesce(p_salt ~ '^[A-Za-z0-9_-]{22}$', false);
$$ language sql immutable security definer set search_path = '';

create or replace function tools.valid_vault_key(in p_key varchar)
returns boolean
as $$
    select coalesce(p_key ~ '^[A-Za-z0-9_-]{40,128}$', false);
$$ language sql immutable security definer set search_path = '';

create or replace function tools.get_note_vault(in p_userId int)
returns table (
    kdfSalt varchar,
    kdfIterations int,
    wrappedKey varchar,
    recoverySalt varchar,
    recoveryIterations int,
    recoveryWrappedKey varchar,
    version int
)
as $$
    select v.kdfSalt, v.kdfIterations, v.wrappedKey, v.recoverySalt, v.recoveryIterations, v.recoveryWrappedKey, v.version
    from tools.note_vault v
    where v.userId = p_userId;
$$ language sql stable security definer set search_path = '';

create or replace function tools.setup_note_vault(
    in p_userId int,
    in p_kdfSalt varchar,
    in p_kdfIterations int,
    in p_wrappedKey varchar,
    in p_recoverySalt varchar,
    in p_recoveryIterations int,
    in p_recoveryWrappedKey varchar,
    out outcode smallint
)
as $$
begin
    if p_userId is null or p_userId <= 0
        or not tools.valid_vault_salt(p_kdfSalt)
        or not tools.valid_vault_salt(p_recoverySalt)
        or not tools.valid_vault_key(p_wrappedKey)
        or not tools.valid_vault_key(p_recoveryWrappedKey)
        or p_kdfIterations is null or p_kdfIterations not between 100000 and 10000000
        or p_recoveryIterations is null or p_recoveryIterations not between 10000 and 10000000 then
        outcode := 4;
        return;
    end if;

    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    insert into tools.note_vault as v (userId, kdfSalt, kdfIterations, wrappedKey, recoverySalt, recoveryIterations, recoveryWrappedKey)
    values (p_userId, p_kdfSalt, p_kdfIterations, p_wrappedKey, p_recoverySalt, p_recoveryIterations, p_recoveryWrappedKey)
    on conflict (userId) do nothing;

    if found then
        outcode := -1;
    else
        outcode := 0;
    end if;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.update_note_vault(
    in p_userId int,
    in p_version int,
    in p_kdfSalt varchar,
    in p_kdfIterations int,
    in p_wrappedKey varchar,
    in p_recoverySalt varchar,
    in p_recoveryIterations int,
    in p_recoveryWrappedKey varchar,
    out outcode smallint
)
as $$
declare
    v_version int;
    v_keepRecovery boolean := p_recoverySalt is null and p_recoveryIterations is null and p_recoveryWrappedKey is null;
begin
    if p_userId is null or p_userId <= 0 or p_version is null
        or not tools.valid_vault_salt(p_kdfSalt)
        or not tools.valid_vault_key(p_wrappedKey)
        or p_kdfIterations is null or p_kdfIterations not between 100000 and 10000000
        or (not v_keepRecovery and (
            not tools.valid_vault_salt(p_recoverySalt)
            or not tools.valid_vault_key(p_recoveryWrappedKey)
            or p_recoveryIterations is null or p_recoveryIterations not between 10000 and 10000000
        )) then
        outcode := 4;
        return;
    end if;

    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    select v.version into v_version from tools.note_vault v where v.userId = p_userId for update;

    if not found then
        outcode := 1;
        return;
    end if;
    if v_version <> p_version then
        outcode := 0;
        return;
    end if;

    update tools.note_vault v
    set kdfSalt = p_kdfSalt,
        kdfIterations = p_kdfIterations,
        wrappedKey = p_wrappedKey,
        recoverySalt = case when v_keepRecovery then v.recoverySalt else p_recoverySalt end,
        recoveryIterations = case when v_keepRecovery then v.recoveryIterations else p_recoveryIterations end,
        recoveryWrappedKey = case when v_keepRecovery then v.recoveryWrappedKey else p_recoveryWrappedKey end,
        version = v.version + 1,
        updatedAt = now()
    where v.userId = p_userId;

    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.reset_note_vault(
    in p_userId int,
    out outcode smallint
)
as $$
begin
    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    perform 1 from tools.note_vault v where v.userId = p_userId for update;

    if not found then
        outcode := 1;
        return;
    end if;

    perform 1 from tools.note n
    where n.userId = p_userId and n.encrypted
    order by n.id
    for update;

    if exists (
        select 1 from tools.note n
        where n.userId = p_userId and n.encrypted
            and n.lockEditorId is not null and n.lockExpiresAt > now()
    ) then
        outcode := 3;
        return;
    end if;

    delete from tools.published_note pn
    using tools.note n
    where n.id = pn.noteId and n.userId = p_userId and n.encrypted;
    delete from tools.note n where n.userId = p_userId and n.encrypted;
    delete from tools.note_vault v where v.userId = p_userId;

    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.begin_publish(
    in p_userId int,
    in p_noteId int,
    in p_publicId uuid,
    out publicId uuid,
    out title varchar,
    out content text,
    out noteVersion int,
    out noteUpdatedAt timestamptz,
    out outcode smallint
)
as $$
declare
    v_encrypted boolean;
    v_published boolean;
    v_max int;
    v_count int;
begin
    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    select n.title, n.content, n.version, n.updatedAt, n.encrypted
    into title, content, noteVersion, noteUpdatedAt, v_encrypted
    from tools.note n where n.id = p_noteId and n.userId = p_userId for update;

    if not found then
        outcode := 1;
        return;
    end if;
    if v_encrypted then
        title := null;
        content := null;
        outcode := 3;
        return;
    end if;

    select pn.publicId, pn.publishedAt is not null into publicId, v_published
    from tools.published_note pn where pn.noteId = p_noteId and pn.userId = p_userId;

    if not coalesce(v_published, false) then
        select l.maxPublished into v_max from tools.note_limits(p_userId) l;
        select count(*) into v_count from tools.published_note pn where pn.userId = p_userId and pn.publishedAt is not null;
        if v_count >= v_max then
            publicId := null;
            title := null;
            content := null;
            outcode := 4;
            return;
        end if;
    end if;

    if publicId is null then
        insert into tools.published_note as pn (noteId, userId, publicId)
        values (p_noteId, p_userId, p_publicId)
        returning pn.publicId into publicId;
    end if;

    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        publicId := null;
        title := null;
        content := null;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.finish_publish(
    in p_userId int,
    in p_noteId int,
    in p_version int,
    out outcode smallint
)
as $$
declare
    v_encrypted boolean;
begin
    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    select n.encrypted into v_encrypted
    from tools.note n where n.id = p_noteId and n.userId = p_userId for update;

    if not found then
        outcode := 1;
        return;
    end if;
    if v_encrypted then
        outcode := 3;
        return;
    end if;

    update tools.published_note pn
    set publishedAt = now(),
        publishedVersion = p_version,
        updatedAt = now()
    where pn.noteId = p_noteId and pn.userId = p_userId;

    if not found then
        outcode := 1;
        return;
    end if;

    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.unpublish_note(
    in p_userId int,
    in p_noteId int,
    out publicId uuid,
    out outcode smallint
)
as $$
begin
    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    update tools.published_note pn
    set publishedAt = null,
        publishedVersion = null,
        updatedAt = now()
    where pn.noteId = p_noteId and pn.userId = p_userId and pn.publishedAt is not null
    returning pn.publicId into publicId;

    if not found then
        outcode := 1;
        return;
    end if;

    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        publicId := null;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.list_published(in p_userId int)
returns table (
    noteId int,
    publicId uuid,
    title varchar,
    folder varchar,
    publishedAt timestamptz,
    publishedVersion int,
    noteVersion int
)
as $$
    select pn.noteId, pn.publicId, n.title, n.folder, pn.publishedAt, pn.publishedVersion, n.version
    from tools.published_note pn
    join tools.note n on n.id = pn.noteId and n.userId = pn.userId
    where pn.userId = p_userId and pn.publishedAt is not null
    order by pn.publishedAt desc, pn.noteId;
$$ language sql stable security definer set search_path = '';

create or replace function tools.list_all_published()
returns table (
    userId int,
    noteId int,
    publicId uuid,
    title varchar,
    folder varchar,
    publishedAt timestamptz,
    publishedVersion int,
    noteVersion int
)
as $$
    select pn.userId, pn.noteId, pn.publicId, n.title, n.folder, pn.publishedAt, pn.publishedVersion, n.version
    from tools.published_note pn
    join tools.note n on n.id = pn.noteId and n.userId = pn.userId
    where pn.publishedAt is not null
    order by pn.publishedAt desc, pn.noteId;
$$ language sql stable security definer set search_path = '';

revoke insert, update, delete on table
    tools.note,
    tools.note_quota,
    tools.note_vault,
    tools.note_version,
    tools.published_note
from tools_service;

grant select on table
    tools.note,
    tools.note_quota,
    tools.note_vault,
    tools.note_version,
    tools.published_note
to tools_service;

revoke execute on function
    tools.valid_folder(varchar),
    tools.valid_title(varchar),
    tools.in_folder(varchar, varchar),
    tools.move_path(varchar, int, varchar),
    tools.note_limits(int),
    tools.note_search_vector(varchar, text),
    tools.add_note_version(int, int, text, int, int, varchar),
    tools.create_note(int, varchar, varchar, text, boolean),
    tools.save_note(int, int, uuid, int, text, boolean, boolean, varchar),
    tools.restore_note(int, int, int, int, uuid),
    tools.search_notes(int, varchar, boolean, varchar[]),
    tools.rename_note(int, int, varchar, varchar, uuid),
    tools.delete_note(int, int, uuid),
    tools.move_folder(int, varchar, varchar),
    tools.delete_folder(int, varchar),
    tools.lock_note(int, int, uuid, varchar, boolean),
    tools.release_note(int, int, uuid),
    tools.set_note_quota(int, int, int, int),
    tools.valid_vault_salt(varchar),
    tools.valid_vault_key(varchar),
    tools.get_note_vault(int),
    tools.setup_note_vault(int, varchar, int, varchar, varchar, int, varchar),
    tools.update_note_vault(int, int, varchar, int, varchar, varchar, int, varchar),
    tools.reset_note_vault(int),
    tools.begin_publish(int, int, uuid),
    tools.finish_publish(int, int, int),
    tools.unpublish_note(int, int),
    tools.list_published(int),
    tools.list_all_published()
from public;

grant execute on function
    tools.note_limits(int),
    tools.create_note(int, varchar, varchar, text, boolean),
    tools.save_note(int, int, uuid, int, text, boolean, boolean, varchar),
    tools.restore_note(int, int, int, int, uuid),
    tools.search_notes(int, varchar, boolean, varchar[]),
    tools.rename_note(int, int, varchar, varchar, uuid),
    tools.delete_note(int, int, uuid),
    tools.move_folder(int, varchar, varchar),
    tools.delete_folder(int, varchar),
    tools.lock_note(int, int, uuid, varchar, boolean),
    tools.release_note(int, int, uuid),
    tools.set_note_quota(int, int, int, int),
    tools.get_note_vault(int),
    tools.setup_note_vault(int, varchar, int, varchar, varchar, int, varchar),
    tools.update_note_vault(int, int, varchar, int, varchar, varchar, int, varchar),
    tools.reset_note_vault(int),
    tools.begin_publish(int, int, uuid),
    tools.finish_publish(int, int, int),
    tools.unpublish_note(int, int),
    tools.list_published(int),
    tools.list_all_published()
to tools_service;
