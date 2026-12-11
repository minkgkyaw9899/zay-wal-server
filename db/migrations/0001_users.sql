-- +goose Up
CREATE TABLE users (
    id                  uuid PRIMARY KEY DEFAULT uuidv7(),
    email               text        NOT NULL,
    display_name        text        NOT NULL,
    language            text        NOT NULL,
    password_hash       text        NOT NULL,
    password_changed_at timestamptz NOT NULL,
    created_at          timestamptz NOT NULL,
    updated_at          timestamptz NOT NULL,
    CONSTRAINT users_email_unique UNIQUE (email),
    CONSTRAINT users_email_lower CHECK (email = lower(email)),
    CONSTRAINT users_email_len CHECK (char_length(email) BETWEEN 3 AND 254),
    CONSTRAINT users_display_name_len CHECK (char_length(display_name) BETWEEN 1 AND 80),
    CONSTRAINT users_language_valid CHECK (language IN ('my', 'en', 'vi'))
);

-- The app user gets only what it needs. No DELETE (no account deletion in this phase), no DDL.
GRANT SELECT, INSERT, UPDATE ON users TO zaywal_app;

-- +goose Down
DROP TABLE users;
