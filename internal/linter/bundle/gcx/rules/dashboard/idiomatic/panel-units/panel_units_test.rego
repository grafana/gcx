package gcx.rules.dashboard.idiomatic["panel-units_test"]

import data.gcx.utils

import data.gcx.rules.dashboard.idiomatic["panel-units"] as rule

_test_v1_panel(unit) := {
	"id": 4,
	"datasource": {
		"type": "prometheus",
		"uid": "grafanacloud-prom",
	},
	"fieldConfig": {
		"defaults": {
			"color": {"fixedColor": "green", "mode": "fixed"},
			"unit": unit,
		},
		"overrides": [],
	},
	"options": {
		"colorMode": "value",
		"wideLayout": true,
	},
	"targets": [{
		"expr": "time()-process_start_time_seconds{job=\"integrations/forgejo\"}",
		"format": "time_series",
		"instant": true,
		"legendFormat": "__auto",
		"range": false,
		"refId": "A",
	}],
	"title": "Uptime",
	"type": "stat",
}

_test_v2_panel(unit) := {
	"kind": "Panel",
	"spec": {
		"data": {
			"kind": "QueryGroup",
			"spec": {
				"queries": [{
					"kind": "PanelQuery",
					"spec": {
						"...": true,
						"refId": "A",
					},
				}],
				"queryOptions": {},
				"transformations": [],
			},
		},
		"description": "",
		"id": 1,
		"title": "Temperatures",
		"vizConfig": {
			"group": "timeseries",
			"kind": "VizConfig",
			"spec": {
				"fieldConfig": {
					"defaults": {
						"color": {"mode": "palette-classic"},
						"custom": {"axisBorderShow": false},
						"thresholds": {
							"mode": "absolute",
							"steps": [
								{
									"color": "green",
									"value": 0,
								},
								{
									"color": "red",
									"value": 80,
								},
							],
						},
						"unit": unit,
					},
					"overrides": [],
				},
				"options": {
					"legend": {
						"calcs": ["lastNotNull"],
						"displayMode": "list",
						"placement": "bottom",
						"showLegend": true,
					},
					"tooltip": {
						"hideZeros": false,
						"mode": "single",
						"sort": "none",
					},
				},
			},
		},
	},
}

test_dashboard_v1_with_no_panels if {
	resource := {
		"kind": "Dashboard",
		"apiVersion": "dashboard.grafana.app/v1beta1",
		"metadata": {"name": "test-dashboard"},
		"spec": {"panels": []},
	}

	report := rule.report with input as resource

	assert_reports_match(report, set())
}

test_dashboard_v1_with_valid_unit if {
	resource := {
		"kind": "Dashboard",
		"apiVersion": "dashboard.grafana.app/v1beta1",
		"metadata": {"name": "test-dashboard"},
		"spec": {"panels": [_test_v1_panel("s")]},
	}

	report := rule.report with input as resource

	assert_reports_match(report, set())
}

test_dashboard_v1_with_invalid_unit if {
	resource := {
		"kind": "Dashboard",
		"apiVersion": "dashboard.grafana.app/v1beta1",
		"metadata": {"name": "test-dashboard"},
		"spec": {"panels": [_test_v1_panel("invalid")]},
	}

	report := rule.report with input as resource

	assert_reports_match(report, {{
		"category": "idiomatic",
		"description": "Panels should use valid units.",
		"details": "panel 4 uses invalid unit 'invalid'",
		"related_resources": [{"description": "documentation", "ref": "https://github.com/grafana/gcx/blob/main/docs/sources/resources/linter-rules/dashboard/panel-units.md"}],
		"resource_type": "dashboard",
		"rule": "panel-units",
		"severity": "warning",
	}})
}

test_dashboard_v2_with_no_panels if {
	resource := {
		"kind": "Dashboard",
		"apiVersion": "dashboard.grafana.app/v2beta1",
		"metadata": {"name": "test-dashboard"},
		"spec": {"elements": {}},
	}

	report := rule.report with input as resource

	assert_reports_match(report, set())
}

test_dashboard_v2_with_valid_unit if {
	resource := {
		"kind": "Dashboard",
		"apiVersion": "dashboard.grafana.app/v2beta1",
		"metadata": {"name": "test-dashboard"},
		"spec": {"elements": {"panel-1": _test_v2_panel("celsius")}},
	}

	report := rule.report with input as resource

	assert_reports_match(report, set())
}

test_dashboard_v2_with_invalid_unit if {
	resource := {
		"kind": "Dashboard",
		"apiVersion": "dashboard.grafana.app/v2beta1",
		"metadata": {"name": "test-dashboard"},
		"spec": {"elements": {"panel-1": _test_v2_panel("invalid")}},
	}

	report := rule.report with input as resource

	assert_reports_match(report, {{
		"category": "idiomatic",
		"description": "Panels should use valid units.",
		"details": "panel 'panel-1' uses invalid unit 'invalid'",
		"related_resources": [{"description": "documentation", "ref": "https://github.com/grafana/gcx/blob/main/docs/sources/resources/linter-rules/dashboard/panel-units.md"}],
		"resource_type": "dashboard",
		"rule": "panel-units",
		"severity": "warning",
	}})
}

# Grafana custom units: getValueFormat in valueFormats.ts accepts "<kind>:<text>"
# for these kinds, so the linter must too.
_custom_unit_cases := {
	"count:lines/s",
	"count:req",
	"suffix:req",
	"prefix:~",
	"si:mB",
	"si:req",
	"time:YYYY",
	"currency:CHF",
	"currency:financial:€:suffix",
	"bool:yes/no",
}

# Not custom kinds, and not in the fixed list.
_invalid_unit_cases := {"bogus:x", "invalid", ":req", "count"}

_test_dashboard_v1(units) := {
	"kind": "Dashboard",
	"apiVersion": "dashboard.grafana.app/v1beta1",
	"metadata": {"name": "test-dashboard"},
	"spec": {"panels": [_test_v1_panel(u) | some u in units]},
}

_test_dashboard_v2(panels) := {
	"kind": "Dashboard",
	"apiVersion": "dashboard.grafana.app/v2beta1",
	"metadata": {"name": "test-dashboard"},
	"spec": {"elements": panels},
}

test_dashboard_v1_with_custom_units if {
	every unit in _custom_unit_cases {
		report := rule.report with input as _test_dashboard_v1([unit])
		count(report) == 0
	}
}

test_dashboard_v2_with_custom_units if {
	every unit in _custom_unit_cases {
		report := rule.report with input as _test_dashboard_v2({"panel-1": _test_v2_panel(unit)})
		count(report) == 0
	}
}

test_dashboard_v1_still_flags_unknown_units if {
	every unit in _invalid_unit_cases {
		report := rule.report with input as _test_dashboard_v1([unit])
		count(report) == 1
	}
}

test_dashboard_v2_still_flags_unknown_units if {
	every unit in _invalid_unit_cases {
		report := rule.report with input as _test_dashboard_v2({"panel-1": _test_v2_panel(unit)})
		count(report) == 1
	}
}

# The finding must name the invalid panel, not the panel at the same index in
# the full panel list.
test_dashboard_v2_reports_the_invalid_panel if {
	report := rule.report with input as _test_dashboard_v2({
		"p-a": _test_v2_panel("reqps"),
		"p-b": _test_v2_panel("count:req"),
		"p-c": _test_v2_panel("bogus:x"),
	})

	count(report) == 1
	some v in report
	v.details == "panel 'p-c' uses invalid unit 'bogus:x'"
}
