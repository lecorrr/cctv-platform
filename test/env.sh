# shellcheck shell=sh
# Where the databases of test/compose.yaml are. For "make test-integration" and "make bench".
export TEST_POSTGRES_URL=postgres://postgres:test@127.0.0.1:18432/postgres
export TEST_CLICKHOUSE_ADDR=127.0.0.1:19000 TEST_CLICKHOUSE_USER=test TEST_CLICKHOUSE_PASSWORD=test
export TEST_QDRANT_HOST=127.0.0.1 TEST_QDRANT_PORT=16334 TEST_QDRANT_API_KEY=test-key
export CLICKHOUSE_ADDR=$TEST_CLICKHOUSE_ADDR CLICKHOUSE_USER=test CLICKHOUSE_PASSWORD=test
export QDRANT_HOST=127.0.0.1 QDRANT_PORT=16334 QDRANT_API_KEY=test-key QDRANT_COLLECTION=bench
