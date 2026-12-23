{{if eq .Lang "ja"}}構造化された検証済み測定レポート（コード規模または性能ベンチマーク）を取り込み、サーバーに対帳と归因を再計算させます。シェルコマンドや任意のスクリプトは実行されません。同じ idempotency_key と同じ内容の再送は既存結果を返し、内容が違えば競合します。collection_authorized が必要です。verified_self、verified_external、delta などの归因値は送信せず、成果物の事実、series_id、値、測定時刻、環境、標本数、コミット範囲とファイル範囲だけを渡してください。{{else if eq .Lang "en"}}Ingest one structured, verified code-scale or performance-benchmark report and let the server recompute reconciliation and attribution. No shell command or arbitrary script is executed. Repeating the same idempotency_key with identical content returns the earlier result; different content conflicts. Collection authorization is required. Do not send verified_self, verified_external, delta or other attribution claims: pass artifact facts, series IDs, values, measurement time, environment, sample count, commit range and file scope only.{{else}}摄入一份已核验的结构化代码规模或性能基准报告，并由服务端重新计算对账与归因。不会执行 Shell 命令或任意脚本。相同 idempotency_key 和相同内容的重放返回已有结果，同键不同内容返回冲突。需要 collection_authorized。不要提交 verified_self、verified_external、delta 等归因声明，只传产物事实、序列 ID、数值、测量时间、环境、样本数、提交区间和文件口径。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "tenure_id", "cycle_id", "artifact_id", "source_ref", "kind", "measured_at"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "cycle_id": {"type": "string"},
    "artifact_id": {"type": "string", "maxLength": 160},
    "idempotency_key": {"type": "string", "maxLength": 256},
    "source_ref": {"type": "string", "maxLength": 1024},
    "kind": {"type": "string", "enum": ["code_scale_report", "benchmark_report"]},
    "measured_at": {"type": "string", "format": "date-time"},
    "main_commit": {"type": "string"},
    "base_commit": {"type": "string"},
    "mainline_order": {"type": "integer", "minimum": 0},
    "definition_version": {"type": "string"},
    "code_scale": {
      "type": "object",
      "additionalProperties": false,
      "required": ["file_scope", "values"],
      "properties": {
        "file_scope": {"type": "string", "maxLength": 512},
        "values": {
          "type": "object",
          "minProperties": 1,
          "additionalProperties": {"type": "number"}
        }
      }
    },
    "benchmark": {
      "type": "object",
      "additionalProperties": false,
      "required": ["env_fingerprint", "sample_count"],
      "properties": {
        "env_fingerprint": {"type": "string"},
        "sample_count": {"type": "integer", "minimum": 1},
        "dispersion": {"type": "number", "minimum": 0},
        "p50": {
          "type": "object",
          "minProperties": 1,
          "additionalProperties": {"type": "number"}
        },
        "p95": {
          "type": "object",
          "minProperties": 1,
          "additionalProperties": {"type": "number"}
        }
      }
    }
  }
}
```
