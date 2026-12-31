-- The reaction that Pit still has to put on the command. NULL: there is nothing to do. Older commands get none.
ALTER TABLE commands
    ADD COLUMN reaction text CHECK (reaction IN ('+1', 'confused'));
