-- Fresh, dedicated development cluster only. Never run on a shared cluster.
CREATE ROLE workforce_owner LOGIN PASSWORD 'workforce_owner_dev' NOSUPERUSER NOCREATEDB NOCREATEROLE;
CREATE ROLE workforce_runtime LOGIN PASSWORD 'workforce_runtime_dev' NOSUPERUSER NOCREATEDB NOCREATEROLE;
CREATE DATABASE amocrm_workforce OWNER workforce_owner;
REVOKE ALL ON DATABASE postgres, template1, amocrm_workforce FROM PUBLIC;
