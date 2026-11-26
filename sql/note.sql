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
    createdAt timestamptz not null default now(),
    updatedAt timestamptz not null default now()
);
create unique index if not exists ux_note_userId_folder_title on tools.note(userId, lower(folder), lower(title));

create table if not exists tools.note_quota (
    userId int primary key,
    maxNotes int not null check (maxNotes > 0),
    maxBytes int not null check (maxBytes > 0),
    updatedAt timestamptz not null default now()
);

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

create or replace function tools.note_limits(in p_userId int, out maxNotes int, out maxBytes int)
as $$
    select coalesce(q.maxNotes, 500), coalesce(q.maxBytes, 52428800)
    from (select 1) as d
    left join tools.note_quota q on q.userId = p_userId;
$$ language sql stable security definer set search_path = '';

create or replace function tools.create_note(
    in p_userId int,
    in p_folder varchar,
    in p_title varchar,
    in p_content text,
    out noteId int,
    out noteFolder varchar,
    out noteTitle varchar,
    out noteSize int,
    out noteVersion int,
    out noteCreatedAt timestamptz,
    out noteUpdatedAt timestamptz,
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
    if not tools.valid_folder(p_folder) or not tools.valid_title(p_title) or v_size > 1048576 then
        outcode := 4;
        return;
    end if;

    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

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

    insert into tools.note as n (userId, folder, title, content, size)
    values (p_userId, p_folder, p_title, p_content, v_size)
    returning n.id, n.folder, n.title, n.size, n.version, n.createdAt, n.updatedAt
    into noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt;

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
    out noteId int,
    out noteFolder varchar,
    out noteTitle varchar,
    out noteSize int,
    out noteVersion int,
    out noteCreatedAt timestamptz,
    out noteUpdatedAt timestamptz,
    out outcode smallint
)
as $$
declare
    v_size int := octet_length(p_content);
    v_editor uuid;
    v_expires timestamptz;
    v_version int;
    v_oldSize int;
    v_maxBytes int;
    v_bytes bigint;
begin
    if v_size > 1048576 then
        outcode := 4;
        return;
    end if;

    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);

    select n.lockEditorId, n.lockExpiresAt, n.version, n.size
    into v_editor, v_expires, v_version, v_oldSize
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

    if v_size > v_oldSize then
        select l.maxBytes into v_maxBytes from tools.note_limits(p_userId) l;
        select coalesce(sum(n.size), 0) into v_bytes from tools.note n where n.userId = p_userId;
        if v_bytes - v_oldSize + v_size > v_maxBytes then
            outcode := 7;
            return;
        end if;
    end if;

    update tools.note n
    set content = p_content,
        size = v_size,
        version = n.version + 1,
        updatedAt = now(),
        lockExpiresAt = now() + interval '120 seconds'
    where n.id = p_id
    returning n.id, n.folder, n.title, n.size, n.version, n.createdAt, n.updatedAt
    into noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt;

    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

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
    returning n.id, n.folder, n.title, n.size, n.version, n.createdAt, n.updatedAt
    into noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt;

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
    out outcode smallint
)
as $$
declare
    v_editor uuid;
    v_expires timestamptz;
begin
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
    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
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

    delete from tools.note n where n.userId = p_userId and tools.in_folder(n.folder, p_folder);
    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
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
    out outcode smallint
)
as $$
begin
    if p_userId is null or p_userId <= 0 or p_maxNotes not between 1 and 100000 or p_maxBytes < 1048576 then
        outcode := 4;
        return;
    end if;

    insert into tools.note_quota as q (userId, maxNotes, maxBytes)
    values (p_userId, p_maxNotes, p_maxBytes)
    on conflict (userId) do update
    set maxNotes = excluded.maxNotes,
        maxBytes = excluded.maxBytes,
        updatedAt = now();

    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

revoke insert, update, delete on table
    tools.note,
    tools.note_quota
from tools_service;

grant select on table
    tools.note,
    tools.note_quota
to tools_service;

revoke execute on function
    tools.valid_folder(varchar),
    tools.valid_title(varchar),
    tools.in_folder(varchar, varchar),
    tools.move_path(varchar, int, varchar),
    tools.note_limits(int),
    tools.create_note(int, varchar, varchar, text),
    tools.save_note(int, int, uuid, int, text),
    tools.rename_note(int, int, varchar, varchar, uuid),
    tools.delete_note(int, int, uuid),
    tools.move_folder(int, varchar, varchar),
    tools.delete_folder(int, varchar),
    tools.lock_note(int, int, uuid, varchar, boolean),
    tools.release_note(int, int, uuid),
    tools.set_note_quota(int, int, int)
from public;

grant execute on function
    tools.note_limits(int),
    tools.create_note(int, varchar, varchar, text),
    tools.save_note(int, int, uuid, int, text),
    tools.rename_note(int, int, varchar, varchar, uuid),
    tools.delete_note(int, int, uuid),
    tools.move_folder(int, varchar, varchar),
    tools.delete_folder(int, varchar),
    tools.lock_note(int, int, uuid, varchar, boolean),
    tools.release_note(int, int, uuid),
    tools.set_note_quota(int, int, int)
to tools_service;
