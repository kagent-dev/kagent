# Structured Output

An agent's template can declare a JSON Schema for its successful terminal
response. The template's `outputSchema` field holds the schema inline;
`outputSchemaFrom` selects JSON from a same-namespace ConfigMap. The two fields
are mutually exclusive. These fields work in both `Agent.spec.template.inline`
and a reusable `AgentTemplate.spec`.

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: Harness
metadata:
  name: kagent
  namespace: kagent
spec:
  kagent: {}
  substrate:
    workerPoolRef:
      name: kagent-default
    snapshotPolicy:
      location: s3://snapshots/kagent/
---
apiVersion: api.kagent.dev/v1alpha3
kind: Agent
metadata:
  name: data-extractor
  namespace: kagent
spec:
  template:
    inline:
      modelConfig:
        name: default-model-config
      outputSchema:
        type: object
        properties:
          status:
            type: string
          payload:
            type: object
        required: [status, payload]
        additionalProperties: false
  harnessRef:
    name: kagent
```

This Harness uses the release's default Go ADK image. To override it, set
`spec.workload.image` to a full image reference including its `@sha256:` digest.
Choose your snapshot location; the referenced ModelConfig and WorkerPool must
already exist.

The translator resolves ConfigMap references, validates the portable schema
profile, and records a canonical schema and digest in the immutable prepared
revision. Invalid schemas and unsupported Harnesses fail compilation. The
kagent Harness supports structured output in its Go ADK runtime;
Codex, Claude, and BYO Harnesses do not currently support it.

Each contract belongs to the template that declares it. A parent can return
prose while two [Shared AsTool children](a2a-subagents.md) return independently
checked findings. The parent's schema never propagates to a child.

## Root A2A response contract

The runtime suppresses partial root-answer fragments, validates the complete
value, and publishes the successful result as one A2A `DataPart` with media
type `application/json`. The part also carries the canonical schema digest in
`kagent.dev/a2a/output-schema-sha256`. The generated Agent Card advertises
`application/json` as its default output mode.

Progress updates, tool events, approval requests, and input-required messages
keep their existing representations. Consequently, a streaming client that
only needs the answer reads the last content-bearing artifact before the Task
reaches `TASK_STATE_COMPLETED`. The gateway persists and relays these events
without interpreting the structured payload.

Structured output has no text fallback. Provider refusal, incomplete output,
invalid JSON, or schema validation failure fails the Task. Invalid model output
is not published or included in errors because it may contain sensitive data.

## Shared AsTool results

Bind a reviewer with `subAgent.mode: AsTool` and put the following fields on
the **reviewer's** `AgentTemplate.spec`. A ConfigMap selected with
`outputSchemaFrom` works the same way.

```yaml
outputSchemaStrict: true
outputSchema:
  type: object
  properties:
    verdict: {type: string, enum: [supported, refuted, unknown]}
    evidence: {type: string}
  required: [verdict, evidence]
  additionalProperties: false
```

This path requires the kagent Harness, a matching Go ADK image, and an OpenAI
child ModelConfig using Chat Completions (the default) with `n` omitted or 1.
Other providers and API formats are unsupported for structured children.
OpenAI-compatible endpoints must support tools and streaming. For example,
a Qwen endpoint may send prose alongside `set_model_response`. Only the
function arguments count as the answer.
Handoff ignores child schemas. A child without a schema keeps its usual behavior.

The adapter offers the reserved function `set_model_response` alongside the
child's tools. It supplies the canonical schema and strict flag on that function
and omits `response_format` so the model can request evidence. The function
must be the only call in the final turn. The adapter validates its arguments
without a second model turn. If any evidence call has malformed arguments,
the adapter rejects the entire batch before dispatch.
A direct JSON answer must pass the same checks. A conflicting tool name fails
the invocation.

The parent receives the checked JSON as text. In the A2A task, the result
retains the original binding name and call ID in the tool activity.

```json
{"result":"{\"verdict\":\"refuted\",\"evidence\":\"No matching events.\"}"}
```

An invalid or empty answer, duplicate key, refusal or incomplete response
fails that call. The parent and other calls can continue. The failed response is
`{"isError":true,"error":"Child output validation failed."}`. A client requiring
reviews must check each recorded outcome even if the parent task completed.
The schema checks the shape of a finding. For example, a reviewer can return
a valid `supported` verdict with evidence that contradicts it. Applications
still need to check the evidence. The root Agent Card and final artifact
remain independent.

## Portable schema profile

Schemas must have an object root. The portable profile supports primitive JSON
types, nested objects and arrays, `properties`, `required`,
`additionalProperties`, `items`, `enum`, `const`, `anyOf`, titles and
descriptions, non-recursive local references through `$defs`, and type lists
such as `type: [string, "null"]`. String schemas can also use `pattern`, in RE2
syntax, and `format`, limited to the formats that both OpenAI and Claude
document.

External or recursive references, conditional schemas, tuple arrays, and other
unsupported keywords are rejected during compilation rather than silently
weakened for a provider. A provider or model can still reject structured output
at runtime. A rejection fails the affected AsTool call or the root Task.

The schema is enforced in two places. The provider may constrain generation,
and the runtime validates every final answer. Each provider receives the schema
in the form it accepts. OpenAI, Azure OpenAI, Foundry, Claude, and Bedrock get
it unchanged. Gemini and Mistral get a copy converted to Google's schema
format. It keeps `pattern` and the supported formats but drops keywords that
format lacks, such as `const`. Ollama and SAP AI Core get no schema. The final
validator checks the canonical schema, so a provider that ignores a keyword
still cannot complete a Task with a nonconforming answer. The one exception is
`format`, which JSON Schema 2020-12 treats as an annotation. kagent forwards it
to the provider and does not check it on the answer.

Compilation also rejects a schema that would fail every request on a known
provider, so the Agent reports the problem at reconcile time instead of each
Task failing.

Schemas that exceed fixed size and complexity limits fail compilation.

The semantic resolution code is in
[`go/core/internal/translator/outputschema.go`](../../go/core/internal/translator/outputschema.go).
The Go ADK runtime validates child results before returning them to the parent.
The A2A executor validates and publishes the root result.

## Strict mode

`outputSchemaStrict` asks OpenAI, Azure OpenAI, and Foundry to constrain
generation to the schema. kagent sends `strict` on every request to those
providers, `false` unless the field is `true`, because the Responses API is
strict when `strict` is omitted. Other providers never receive it, and the final
validator applies in both modes.

Strict mode accepts fewer schemas. Compilation applies its rules for every
provider, so a schema stays valid when its ModelConfig changes provider.

## References

- [OpenAI Structured Outputs](https://platform.openai.com/docs/guides/structured-outputs)
- [Gemini structured outputs](https://ai.google.dev/gemini-api/docs/structured-output)
- [Claude structured outputs](https://platform.claude.com/docs/en/build-with-claude/structured-outputs)
- [Amazon Bedrock structured outputs](https://docs.aws.amazon.com/bedrock/latest/userguide/structured-output.html)
