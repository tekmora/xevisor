    - name: xe-dmem-enforcement
      rules:
        # The plugin is disconnected from containerd's NRI socket. Not an
        # outage: containers are created unmodified while it is away — but
        # nothing is enforced either, so caps silently stop applying.
        - alert: XeDmemNriNotRegistered
          expr: xe_dmem_nri_ready == 0
          for: 10m
          labels:
            severity: warning
          annotations:
            summary: "xe-dmem-nri not registered with containerd on {{ $labels.instance }}"
            description: "Plugin up but not attached to the NRI socket for 10m — new GPU containers are being created WITHOUT their dmem.max cap. Check containerd NRI (`ctr plugins ls`) and the plugin logs."

        # Fail-open fired: an annotated workload was created unmodified. The
        # pod believes it is capped and is not.
        - alert: XeDmemCapNotApplied
          expr: |
            increase(xe_dmem_nri_adjustments_total{result!="applied",reason!~"no_annotation|container_not_selected"}[15m]) > 0
          for: 5m
          labels:
            severity: warning
          annotations:
            summary: "xe-dmem cap not applied on {{ $labels.instance }} ({{ $labels.reason }})"
            description: "An annotated GPU container was created UNMODIFIED (reason {{ $labels.reason }}) — fail-open by design, but the workload is running uncapped. Fix the annotation or the device resolution before assuming enforcement."
