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

        # Cap approaching. Read from the container cgroup's own dmem.max, so
        # this proves the cap exists rather than inferring it from usage.
        - alert: XeDmemPodNearCap
          expr: |
            xe_dmem_pod_used_bytes / on(instance, pod_uid, region) xe_dmem_pod_max_bytes > 0.93
          for: 5m
          labels:
            severity: warning
          annotations:
            summary: "xe-dmem pod {{ $labels.pod_uid }} near its VRAM cap"
            description: "Pod {{ $labels.pod_uid }} at {{ $value | humanizePercentage }} of its dmem.max on {{ $labels.region }} for 5m — the next allocation evicts to system RAM (~16x throughput cliff). Raise the cap or shrink the working set."

        # THE cap-is-hurting detector. Exactly the retained combined signal
        # from .workingdir2/gpu-unified-backend-design.md: spill above the
        # 256MiB threshold (baseline ~40MiB) AND dmem/capacity predictive
        # >0.93. A cap can be functioning perfectly and still cause this.
        - alert: XeDmemThrashing
          expr: |
            xe_client_spilled_kib > 262144
            and on(instance)
            (
              max by (instance) (
                xe_dmem_used_bytes / on(instance, region) xe_dmem_capacity_bytes
              ) > 0.93
            )
          for: 2m
          labels:
            severity: critical
          annotations:
            summary: "xe VRAM thrashing under a dmem cap on {{ $labels.instance }}"
            description: "Spill {{ $value | humanize }}KiB (>256MiB) with VRAM >93% for 2m — evicting to system RAM. Do NOT auto-restart: check xe_dmem_pod_max_bytes vs xe_dmem_pod_peak_bytes, then raise or remove the annotation (rollback = delete the pod annotation). Runbook: docs/runbooks/alerts/xe-dmem.md."
