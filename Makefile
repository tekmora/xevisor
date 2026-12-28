.PHONY: verify-all test charts
verify-all: test charts

test:
	cd apps/infra/xe-dmem-nri && go test -mod=readonly -p 2 ./...
	cd apps/infra/xe-vram-exporter && go test -mod=readonly -p 2 ./...

charts:
	python3 -B tests/check_charts.py

.PHONY: alerts
alerts:
	python3 -B tests/check_charts.py --alerts
