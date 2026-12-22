import { Table, Typography } from "antd";
import type { ColumnsType } from "antd/es/table";
import { useTheme } from "@emotion/react";
import type { EgressTLSPassthrough } from "@/api";
import { egressCopy } from "./egressPolicyCopy";

const { Text } = Typography;

/** A policy's TLS passthrough entries, read-only: the UI shows them and does not edit them. */
export function TLSPassthroughTable({ entries }: { entries: readonly EgressTLSPassthrough[] }) {
  const theme = useTheme();
  const mono = { fontFamily: theme.font.mono };
  const columns: ColumnsType<EgressTLSPassthrough> = [
    {
      title: egressCopy.passthroughColumns.hostnames,
      key: "hostnames",
      render: (_, entry) => <Text css={mono}>{entry.hostnames.join(", ")}</Text>,
    },
    {
      title: egressCopy.passthroughColumns.ports,
      key: "ports",
      render: (_, entry) => <Text css={mono}>{entry.ports.numbers.join(", ")}</Text>,
    },
  ];
  return (
    <Table<EgressTLSPassthrough>
      rowKey={(entry) => `${entry.hostnames.join(",")}:${entry.ports.numbers.join(",")}`}
      size="small"
      columns={columns}
      dataSource={[...entries]}
      pagination={false}
      scroll={{ x: "max-content" }}
    />
  );
}
