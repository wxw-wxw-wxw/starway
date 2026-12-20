-- +goose Up
CREATE TABLE course_uuid_search_generation (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    generation UUID NOT NULL DEFAULT gen_random_uuid()
);

INSERT INTO course_uuid_search_generation DEFAULT VALUES;

-- +goose StatementBegin
CREATE FUNCTION update_course_uuid_search_generation()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    UPDATE course_uuid_search_generation SET generation = gen_random_uuid() WHERE singleton;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER course_uuid_search_generation_changed
AFTER INSERT OR DELETE OR UPDATE OF id, teacher_id OR TRUNCATE ON courses
FOR EACH STATEMENT EXECUTE FUNCTION update_course_uuid_search_generation();

-- +goose Down
DROP TRIGGER course_uuid_search_generation_changed ON courses;
DROP FUNCTION update_course_uuid_search_generation();
DROP TABLE course_uuid_search_generation;
