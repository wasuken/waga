(() => {
  const diagram = document.querySelector("pre.mermaid");
  const details = diagram?.closest("details");
  const mermaid = globalThis.mermaid;
  if (!details || !mermaid) {
    return;
  }

  async function renderDiagram() {
    if (!details.open) {
      return;
    }
    details.removeEventListener("toggle", renderDiagram);

    try {
      mermaid.initialize({
        startOnLoad: false,
        securityLevel: "strict",
        htmlLabels: false,
        suppressErrorRendering: true,
      });
      const { svg } = await mermaid.render("article-diagram", diagram.textContent);
      const container = document.createElement("div");
      container.className = "mermaid";
      container.innerHTML = svg;
      diagram.replaceWith(container);
    } catch {
      // 描画に失敗した場合は元のテキストを残す。
    }
  }

  details.addEventListener("toggle", renderDiagram);
  renderDiagram();
})();
