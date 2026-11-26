/*
    OutCodes:
        -1: Success

        0: Record exists

        1: Record not found

        2: Db Error

        4: Invalid input

        6: Pattern limit reached
*/

create table if not exists tools.pattern (
    id int generated always as identity primary key,
    userId int not null,
    title varchar(100) not null,
    pattern text not null,
    delimiter varchar(8) not null,
    hasHeader boolean not null default false,
    trim boolean not null default false,
    createdAt timestamptz not null default now(),
    updatedAt timestamptz not null default now()
);
create unique index if not exists ux_pattern_userId_title on tools.pattern(userId, lower(title));

create or replace function tools.save_pattern(
    in p_id int,
    in p_userId int,
    in p_title varchar,
    in p_pattern text,
    in p_delimiter varchar,
    in p_hasHeader boolean,
    in p_trim boolean,
    out patternId int,
    out patternTitle varchar,
    out patternText text,
    out patternDelimiter varchar,
    out patternHasHeader boolean,
    out patternTrim boolean,
    out patternUpdatedAt timestamptz,
    out outcode smallint
)
as $$
begin
    if p_id is null or p_id < 0
        or p_title is null or char_length(p_title) not between 1 and 100 or p_title !~ '[^[:space:]]'
        or p_pattern is null or p_pattern = '' or octet_length(p_pattern) > 20000
        or p_delimiter is null or char_length(p_delimiter) not between 1 and 8
    then
        outcode := 4;
        return;
    end if;

    if p_id = 0 then
        perform pg_advisory_xact_lock(hashtext('tools.pattern'), p_userId);

        if (select count(*) from tools.pattern p where p.userId = p_userId) >= 200 then
            outcode := 6;
            return;
        end if;

        insert into tools.pattern as p (userId, title, pattern, delimiter, hasHeader, trim)
        values (p_userId, p_title, p_pattern, p_delimiter, coalesce(p_hasHeader, false), coalesce(p_trim, false))
        returning p.id, p.title, p.pattern, p.delimiter, p.hasHeader, p.trim, p.updatedAt
        into patternId, patternTitle, patternText, patternDelimiter, patternHasHeader, patternTrim, patternUpdatedAt;
    else
        update tools.pattern p
        set title = p_title,
            pattern = p_pattern,
            delimiter = p_delimiter,
            hasHeader = coalesce(p_hasHeader, false),
            trim = coalesce(p_trim, false),
            updatedAt = now()
        where p.id = p_id and p.userId = p_userId
        returning p.id, p.title, p.pattern, p.delimiter, p.hasHeader, p.trim, p.updatedAt
        into patternId, patternTitle, patternText, patternDelimiter, patternHasHeader, patternTrim, patternUpdatedAt;

        if not found then
            outcode := 1;
            return;
        end if;
    end if;

    outcode := -1;
exception
    when unique_violation then
        outcode := 0;
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.delete_pattern(
    in p_id int,
    in p_userId int,
    out outcode smallint
)
as $$
begin
    delete from tools.pattern p where p.id = p_id and p.userId = p_userId;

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

revoke insert, update, delete on table
    tools.pattern
from tools_service;

grant select on table
    tools.pattern
to tools_service;

revoke execute on function
    tools.save_pattern(int, int, varchar, text, varchar, boolean, boolean),
    tools.delete_pattern(int, int)
from public;

grant execute on function
    tools.save_pattern(int, int, varchar, text, varchar, boolean, boolean),
    tools.delete_pattern(int, int)
to tools_service;
