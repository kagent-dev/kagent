import type { ThemeConfig } from "antd";

// One shared key, or antd keys each wrapper by `useId` and injects a `<style>` per tool row. Only safe under the root theme.
export const NO_MOTION: ThemeConfig = { token: { motion: false }, cssVar: { key: "css-var-no-motion" } };
