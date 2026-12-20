-- +goose Up
CREATE TABLE teacher_name_search_generation (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    generation UUID NOT NULL DEFAULT gen_random_uuid()
);

INSERT INTO teacher_name_search_generation DEFAULT VALUES;

-- +goose StatementBegin
CREATE FUNCTION update_teacher_name_search_generation()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.role <> 'teacher' THEN
            RETURN NULL;
        END IF;
    ELSIF TG_OP = 'DELETE' THEN
        IF OLD.role <> 'teacher' THEN
            RETURN NULL;
        END IF;
    ELSIF (OLD.role <> 'teacher' AND NEW.role <> 'teacher')
        OR (OLD.username IS NOT DISTINCT FROM NEW.username AND OLD.role IS NOT DISTINCT FROM NEW.role)
    THEN
        RETURN NULL;
    END IF;

    UPDATE teacher_name_search_generation SET generation = gen_random_uuid() WHERE singleton;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER teacher_name_search_generation_changed
AFTER INSERT OR DELETE OR UPDATE OF username, role ON users
FOR EACH ROW EXECUTE FUNCTION update_teacher_name_search_generation();

-- +goose Down
DROP TRIGGER teacher_name_search_generation_changed ON users;
DROP FUNCTION update_teacher_name_search_generation();
DROP TABLE teacher_name_search_generation;
