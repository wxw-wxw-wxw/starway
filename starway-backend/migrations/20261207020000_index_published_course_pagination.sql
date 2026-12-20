-- +goose Up
CREATE INDEX idx_courses_published_pagination ON courses (created_at DESC, id DESC)
    WHERE status = 'published';

-- +goose Down
DROP INDEX idx_courses_published_pagination;
