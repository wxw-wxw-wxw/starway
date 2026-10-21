BEGIN;
-- No future automatic SELECT grants: adding a Runtime data source requires review.
ALTER DEFAULT PRIVILEGES FOR ROLE postgres IN SCHEMA public REVOKE SELECT ON TABLES FROM starway_reader;
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM starway_reader;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM starway_reader;
GRANT SELECT ON TABLE
    conversations, messages, agent_runs, side_threads, side_interactions,
    user_learning_profiles, conversation_pins, context_summaries, learning_events,
    review_plans, review_sessions, review_items, knowledge_points,
    message_vision_analyses
TO starway_reader;
-- Ownership/status predicates need these columns, not password hashes or sessions.
GRANT SELECT (id, status) ON TABLE users TO starway_reader;
COMMIT;
