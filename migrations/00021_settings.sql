-- +goose Up
-- +goose StatementBegin

create table settings (
  key        text primary key,
  value      jsonb not null,
  updated_at timestamptz not null default now()
);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

drop table if exists settings;

-- +goose StatementEnd
