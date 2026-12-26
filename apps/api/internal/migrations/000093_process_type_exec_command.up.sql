-- A second form of a process type's command, beside the shell string: argument
-- lists handed to Docker as they are, so the image's ENTRYPOINT can be kept.
-- NULL keeps the image's value; an empty entrypoint clears it.
ALTER TABLE application_process_types
    ADD COLUMN exec_entrypoint TEXT[],
    ADD COLUMN exec_args       TEXT[],
    ADD CONSTRAINT process_type_one_command_form
        CHECK (btrim(command) = '' OR (exec_entrypoint IS NULL AND exec_args IS NULL));
