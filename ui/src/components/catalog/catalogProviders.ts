/** The gateway's provider names, as this UI's logos and labels know them. */
const PROVIDERS: Record<string, { icon: string; label: string }> = {
  openai: { icon: "OpenAI", label: "OpenAI" },
  anthropic: { icon: "Anthropic", label: "Anthropic" },
  gemini: { icon: "Gemini", label: "Gemini" },
  vertex: { icon: "GeminiVertexAI", label: "Vertex AI" },
  bedrock: { icon: "Bedrock", label: "AWS Bedrock" },
  azure: { icon: "AzureOpenAI", label: "Azure" },
  ollama: { icon: "Ollama", label: "Ollama" },
  mistral: { icon: "Mistral", label: "Mistral" },
};

/** The logo and label of a provider. One this build does not know shows its own name. */
export function catalogProvider(name: string): { icon: string; label: string } {
  return PROVIDERS[name.toLowerCase()] ?? { icon: name, label: name.charAt(0).toUpperCase() + name.slice(1) };
}
