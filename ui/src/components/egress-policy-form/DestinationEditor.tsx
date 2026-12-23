import { useId, type Ref } from "react";
import { Form, Input, Radio, Typography, type InputRef } from "antd";
import { useTheme } from "@emotion/react";
import { EGRESS_LIMITS, isWildcardOrigin } from "@/api";
import { DurationInput } from "@/components/form/DurationInput";
import { secondsFromText, secondsText } from "@/components/form/duration";
import { FieldLabel, FormField } from "@/components/form/FormField";
import { FormRow, FormRowList } from "@/components/form/FormRowList";
import { ListInput } from "@/components/form/ListInput";
import { FieldRow } from "@/components/form/FieldRow";
import { OptionPanel } from "@/components/form/OptionPanel";
import type { FieldValidation } from "@/components/form/useSubmitValidation";
import { egressCopy } from "./egressPolicyCopy";
import {
  destinationFieldKey,
  emptyRule,
  ruleFieldKey,
  type AuthChoice,
  type DestinationDraft,
  type RuleDraft,
  type RuleField,
} from "./egressPolicyDraft";

const { Text } = Typography;

/** The fields of one destination: an origin and its optional rules, one card per rule. */
export function DestinationEditor({
  index,
  row,
  fieldFor,
  onChange,
  disabled,
  originRef,
}: {
  index: number;
  row: DestinationDraft;
  /** The inline message for one of this row's fields, once the form was submitted. */
  fieldFor: (key: string) => FieldValidation;
  onChange: (next: DestinationDraft) => void;
  disabled?: boolean;
  originRef?: Ref<InputRef>;
}) {
  const theme = useTheme();
  const rulesLabelId = useId();
  const update = (patch: Partial<DestinationDraft>) => onChange({ ...row, ...patch });
  const wildcard = isWildcardOrigin(row.origin);
  const testId = (field: string) => `egress-destination-${index}-${field}`;
  // Keyed on the row id, not the index, so an id stays with its row after a removal.
  const fieldId = (field: string) => `egress-destination-${row.id}-${field}-input`;
  const origin = fieldFor(destinationFieldKey(row.id, "origin"));
  const rules = fieldFor(destinationFieldKey(row.id, "rules"));
  // Another card is offered once every card names a credential, so no card stands empty.
  const canAdd = !wildcard && row.rules.every((rule) => rule.auth !== "none");

  const updateRule = (next: RuleDraft) => update({ rules: row.rules.map((rule) => (rule.id === next.id ? next : rule)) });

  return (
    <Form layout="vertical" component="div">
      <FormField
        htmlFor={fieldId("origin")}
        label={egressCopy.form.origin}
        required
        help={egressCopy.form.originHelp}
        {...origin}
      >
        <Input
          id={fieldId("origin")}
          ref={originRef}
          data-testid={testId("origin")}
          value={row.origin}
          placeholder="https://api.example.com"
          disabled={disabled}
          status={origin.error ? "error" : undefined}
          onChange={(event) => update({ origin: event.target.value })}
          css={{ fontFamily: theme.font.mono }}
        />
      </FormField>

      <div role="group" aria-labelledby={rulesLabelId} onBlur={rules.onTouch}>
        <div css={{ marginBottom: theme.space(2) }}>
          <Text strong css={{ display: "block" }}>
            <FieldLabel required={false} id={rulesLabelId}>
              {egressCopy.form.rules}
            </FieldLabel>
          </Text>
          <Text css={{ display: "block", color: theme.color.textMuted }}>
            {wildcard ? egressCopy.form.wildcardNoRules : egressCopy.form.rulesHelp(EGRESS_LIMITS.rules)}
          </Text>
        </div>
        <FormRowList
          data-testid={testId("rules")}
          addLabel={egressCopy.form.addRule}
          onAdd={canAdd ? () => update({ rules: [...row.rules, emptyRule()] }) : undefined}
          addDisabled={disabled || row.rules.length >= EGRESS_LIMITS.rules}
          manageFocus
        >
          {row.rules.map((rule, ruleIndex) => (
            <FormRow
              key={rule.id}
              data-testid={testId(`rule-${ruleIndex}`)}
              title={egressCopy.form.ruleTitle(ruleIndex + 1)}
              removeLabel={egressCopy.form.removeRule(ruleIndex + 1)}
              removeDisabled={disabled}
              onRemove={
                row.rules.length > 1 ? () => update({ rules: row.rules.filter((entry) => entry.id !== rule.id) }) : undefined
              }
            >
              <RuleEditor
                rowId={row.id}
                testId={(field) => testId(`rule-${ruleIndex}-${field}`)}
                number={ruleIndex + 1}
                rule={rule}
                wildcard={wildcard}
                disabled={disabled}
                fieldFor={fieldFor}
                onChange={updateRule}
              />
            </FormRow>
          ))}
        </FormRowList>
        {rules.error ? (
          <Text type="danger" css={{ display: "block", marginTop: theme.space(2) }} data-testid={testId("rules-error")}>
            {rules.error}
          </Text>
        ) : null}
      </div>
    </Form>
  );
}

/** One rule card: which credential it uses, then that credential's fields. */
function RuleEditor({
  rowId,
  testId,
  number,
  rule,
  wildcard,
  disabled,
  fieldFor,
  onChange,
}: {
  rowId: number;
  testId: (field: string) => string;
  /** The rule's position, counted from 1, for labels. */
  number: number;
  rule: RuleDraft;
  wildcard: boolean;
  disabled?: boolean;
  fieldFor: (key: string) => FieldValidation;
  onChange: (next: RuleDraft) => void;
}) {
  const theme = useTheme();
  const update = (patch: Partial<RuleDraft>) => onChange({ ...rule, ...patch });
  // Keyed on ids, not positions, so an id stays with its rule after a removal.
  const fieldId = (field: string) => `egress-destination-${rowId}-rule-${rule.id}-${field}-input`;
  const field = (name: RuleField) => fieldFor(ruleFieldKey(rowId, rule.id, name));
  const error = (name: RuleField) => field(name).error;
  const mono = { fontFamily: theme.font.mono };
  // A token exchange shares the Actor JWT fields: they describe its subject token.
  const exchange = rule.auth === "tokenExchange";

  return (
    <>
      <div css={{ marginBottom: theme.space(rule.auth === "none" ? 0 : 3) }}>
        <Radio.Group
          optionType="button"
          id={fieldId("auth")}
          aria-label={egressCopy.form.ruleCredential(number)}
          data-testid={testId("auth")}
          value={rule.auth}
          disabled={disabled}
          onChange={(event) => update({ auth: event.target.value as AuthChoice })}
          options={[
            { value: "none", label: egressCopy.auth.none },
            { value: "secret", label: egressCopy.auth.secret, disabled: wildcard && rule.auth !== "secret" },
            { value: "actorJwt", label: egressCopy.auth.actorJwt, disabled: wildcard && rule.auth !== "actorJwt" },
            {
              value: "credentialProvider",
              label: egressCopy.auth.credentialProvider,
              disabled: wildcard && rule.auth !== "credentialProvider",
            },
            {
              value: "tokenExchange",
              label: egressCopy.auth.tokenExchange,
              disabled: wildcard && rule.auth !== "tokenExchange",
            },
          ]}
        />
        {error("auth") ? (
          <Text type="danger" css={{ display: "block", marginTop: theme.space(1) }}>
            {error("auth")}
          </Text>
        ) : null}
      </div>

      {rule.auth !== "none" ? (
        <OptionPanel label={egressCopy.form.authSettings(egressCopy.auth[rule.auth], number)} data-testid={testId("panel")}>
          <FormField
            htmlFor={fieldId("header")}
            label={egressCopy.form.header}
            required
            {...field("header")}
            help={egressCopy.form.headerHelp}
          >
            <Input
              id={fieldId("header")}
              data-testid={testId("header")}
              value={rule.header}
              placeholder="Authorization"
              disabled={disabled}
              status={error("header") ? "error" : undefined}
              onChange={(event) => update({ header: event.target.value })}
              css={mono}
            />
          </FormField>
          <FormField
            htmlFor={fieldId("prefix")}
            label={egressCopy.form.prefix}
            required={false}
            {...field("prefix")}
            help={egressCopy.form.prefixHelp}
          >
            <Input
              id={fieldId("prefix")}
              data-testid={testId("prefix")}
              value={rule.prefix}
              placeholder="Bearer "
              disabled={disabled}
              status={error("prefix") ? "error" : undefined}
              onChange={(event) => update({ prefix: event.target.value })}
              css={mono}
            />
          </FormField>
          {rule.auth === "secret" ? (
            <>
              <FormField
                htmlFor={fieldId("secret-name")}
                label={egressCopy.form.secretName}
                required
                {...field("secretName")}
                help={egressCopy.form.secretHelp}
              >
                <Input
                  id={fieldId("secret-name")}
                  data-testid={testId("secret-name")}
                  value={rule.secretName}
                  placeholder="api-credentials"
                  disabled={disabled}
                  status={error("secretName") ? "error" : undefined}
                  onChange={(event) => update({ secretName: event.target.value })}
                />
              </FormField>
              <FormField
                htmlFor={fieldId("secret-key")}
                label={egressCopy.form.secretKey}
                required
                {...field("secretKey")}
                help={egressCopy.form.secretKeyHelp}
              >
                <Input
                  id={fieldId("secret-key")}
                  data-testid={testId("secret-key")}
                  value={rule.secretKey}
                  placeholder="token"
                  disabled={disabled}
                  status={error("secretKey") ? "error" : undefined}
                  onChange={(event) => update({ secretKey: event.target.value })}
                />
              </FormField>
            </>
          ) : rule.auth === "credentialProvider" ? (
            <>
              <FormField
                htmlFor={fieldId("provider-name")}
                label={egressCopy.form.providerName}
                required
                {...field("providerName")}
                help={egressCopy.form.providerNameHelp}
              >
                <Input
                  id={fieldId("provider-name")}
                  data-testid={testId("provider-name")}
                  value={rule.providerName}
                  placeholder="vault.example.com"
                  disabled={disabled}
                  status={error("providerName") ? "error" : undefined}
                  onChange={(event) => update({ providerName: event.target.value })}
                  css={mono}
                />
              </FormField>
              <FormField
                htmlFor={fieldId("provider-path")}
                label={egressCopy.form.providerPath}
                required
                {...field("providerPath")}
                help={egressCopy.form.providerPathHelp}
              >
                <Input
                  id={fieldId("provider-path")}
                  data-testid={testId("provider-path")}
                  value={rule.providerPath}
                  placeholder="my-org/token"
                  disabled={disabled}
                  status={error("providerPath") ? "error" : undefined}
                  onChange={(event) => update({ providerPath: event.target.value })}
                  css={mono}
                />
              </FormField>
            </>
          ) : (
            <div css={{ gridColumn: "1 / -1" }}>
              {exchange ? (
                <FormField
                  htmlFor={fieldId("token-url")}
                  label={egressCopy.form.tokenUrl}
                  required
                  {...field("tokenUrl")}
                  help={egressCopy.form.tokenUrlHelp}
                >
                  <Input
                    id={fieldId("token-url")}
                    data-testid={testId("token-url")}
                    value={rule.tokenUrl}
                    placeholder="https://sts.example.com/token"
                    disabled={disabled}
                    status={error("tokenUrl") ? "error" : undefined}
                    onChange={(event) => update({ tokenUrl: event.target.value })}
                    css={mono}
                  />
                </FormField>
              ) : null}
              <FieldRow columns="minmax(0, 2fr) minmax(0, 1fr)">
                <FormField
                  htmlFor={fieldId("audiences")}
                  label={exchange ? egressCopy.form.subjectAudiences : egressCopy.form.audiences}
                  required
                  {...field("audiences")}
                  help={exchange ? egressCopy.form.subjectAudiencesHelp : egressCopy.form.audiencesHelp}
                >
                  <ListInput
                    id={fieldId("audiences")}
                    data-testid={testId("audiences")}
                    split="commasAndSpaces"
                    unique
                    value={rule.audiences}
                    disabled={disabled}
                    placeholder="https://api.example.com"
                    onChange={(audiences) => update({ audiences })}
                  />
                </FormField>
                <FormField
                  htmlFor={fieldId("lifetime")}
                  label={egressCopy.form.lifetime}
                  required={false}
                  {...field("lifetime")}
                  help={egressCopy.form.lifetimeHelp}
                >
                  <DurationInput
                    id={fieldId("lifetime")}
                    data-testid={testId("lifetime")}
                    value={secondsFromText(rule.expirationSeconds)}
                    placeholder={900}
                    disabled={disabled}
                    status={error("lifetime") ? "error" : undefined}
                    onChange={(seconds) => update({ expirationSeconds: secondsText(seconds === null ? null : Math.round(seconds)) })}
                  />
                </FormField>
              </FieldRow>
              {exchange ? (
                <>
                  <FieldRow columns="minmax(0, 1fr) minmax(0, 1fr)">
                    <FormField
                      htmlFor={fieldId("target-audiences")}
                      label={egressCopy.form.targetAudiences}
                      required={false}
                      {...field("targetAudiences")}
                      help={egressCopy.form.targetAudiencesHelp}
                    >
                      <ListInput
                        id={fieldId("target-audiences")}
                        data-testid={testId("target-audiences")}
                        split="commasAndSpaces"
                        unique
                        value={rule.targetAudiences}
                        disabled={disabled}
                        onChange={(targetAudiences) => update({ targetAudiences })}
                      />
                    </FormField>
                    <FormField
                      htmlFor={fieldId("resources")}
                      label={egressCopy.form.resources}
                      required={false}
                      {...field("resources")}
                      help={egressCopy.form.resourcesHelp}
                    >
                      <ListInput
                        id={fieldId("resources")}
                        data-testid={testId("resources")}
                        split="spaces"
                        unique
                        value={rule.resources}
                        disabled={disabled}
                        placeholder="https://api.example.com"
                        onChange={(resources) => update({ resources })}
                      />
                    </FormField>
                  </FieldRow>
                  <FieldRow columns="minmax(0, 1fr) minmax(0, 1fr)">
                    <FormField
                      htmlFor={fieldId("scopes")}
                      label={egressCopy.form.scopes}
                      required={false}
                      {...field("scopes")}
                      help={egressCopy.form.scopesHelp}
                    >
                      <ListInput
                        id={fieldId("scopes")}
                        data-testid={testId("scopes")}
                        split="commasAndSpaces"
                        unique
                        value={rule.scopes}
                        disabled={disabled}
                        onChange={(scopes) => update({ scopes })}
                      />
                    </FormField>
                    <FormField
                      htmlFor={fieldId("token-type")}
                      label={egressCopy.form.requestedTokenType}
                      required={false}
                      {...field("requestedTokenType")}
                      help={egressCopy.form.requestedTokenTypeHelp}
                    >
                      <Input
                        id={fieldId("token-type")}
                        data-testid={testId("token-type")}
                        value={rule.requestedTokenType}
                        placeholder="urn:ietf:params:oauth:token-type:access_token"
                        disabled={disabled}
                        status={error("requestedTokenType") ? "error" : undefined}
                        onChange={(event) => update({ requestedTokenType: event.target.value })}
                        css={mono}
                      />
                    </FormField>
                  </FieldRow>
                  {rule.additionalParameters.length > 0 ? (
                    <Text type="secondary" data-testid={testId("additional-parameters")}>
                      {egressCopy.form.additionalParametersKept(rule.additionalParameters.length)}
                    </Text>
                  ) : null}
                </>
              ) : null}
            </div>
          )}
        </OptionPanel>
      ) : null}
    </>
  );
}
