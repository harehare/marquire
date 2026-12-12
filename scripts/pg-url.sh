#!/bin/sh
# Prints the connection URL of the compose PostgreSQL, whose host port is chosen by Docker.
set -eu
addr=$(docker compose port postgres 5432)
printf 'postgres://marquire:%s@%s/marquire?sslmode=disable\n' "${MARQUIRE_PG_PASSWORD:-marquire-dev}" "$addr"
