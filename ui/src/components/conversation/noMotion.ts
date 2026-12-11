import type { ThemeConfig } from "antd";

// One shared key: without it antd keys each wrapper by `useId` and injects a `<style>` per tool row.
export const NO_MOTION: ThemeConfig = { token: { motion: false }, cssVar: { key: "css-var-no-motion" } };
