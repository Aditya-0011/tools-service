do $$
begin
    if not exists (select 1 from pg_roles where rolname = 'tools_service') then
        create user tools_service with password 'test@12345';
    end if;
end
$$;
revoke all on database infra from tools_service;
grant connect on database infra to tools_service;

create schema if not exists tools;

grant usage on schema tools to tools_service;

create or replace function tools.delete_user_data(
    in p_userId int,
    out outcode smallint
)
as $$
begin
    perform pg_advisory_xact_lock(hashtext('tools.note'), p_userId);
    perform pg_advisory_xact_lock(hashtext('tools.pattern'), p_userId);

    delete from tools.note n where n.userId = p_userId;
    delete from tools.note_quota q where q.userId = p_userId;
    delete from tools.note_vault v where v.userId = p_userId;
    delete from tools.note_version nv where nv.userId = p_userId;
    delete from tools.published_note pn where pn.userId = p_userId;
    delete from tools.pattern p where p.userId = p_userId;

    outcode := -1;
exception
    when others then
        raise warning 'DB Error: %', sqlerrm;
        outcode := 2;
end;
$$ language plpgsql security definer set search_path = '';

create or replace function tools.list_user_ids()
returns table (userId int)
as $$
begin
    return query
    select n.userId from tools.note n
    union
    select q.userId from tools.note_quota q
    union
    select v.userId from tools.note_vault v
    union
    select nv.userId from tools.note_version nv
    union
    select pn.userId from tools.published_note pn
    union
    select p.userId from tools.pattern p
    order by 1;
end;
$$ language plpgsql stable security definer set search_path = '';

revoke execute on function
    tools.delete_user_data(int),
    tools.list_user_ids()
from public;

grant execute on function
    tools.delete_user_data(int),
    tools.list_user_ids()
to tools_service;
