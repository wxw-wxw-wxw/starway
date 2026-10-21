-- +goose Up

-- repaired 是视觉结果的来源事实：它表示这次结构化分析是否经过一次格式修复，
-- 与 status、model_name、prompt_version、schema_version 一样属于“结果从哪里来”，
-- 必须独立成列，不能塞进 compact_projection、analysis_json 或用日志代替。
--
-- DEFAULT FALSE 只用于兼容升级前已经存在的行；新生产写入必须显式提供真实值，
-- 因此这里不加 NOT NULL 之外的任何推导逻辑。
ALTER TABLE message_vision_analyses
ADD COLUMN repaired BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down

ALTER TABLE message_vision_analyses
DROP COLUMN repaired;
