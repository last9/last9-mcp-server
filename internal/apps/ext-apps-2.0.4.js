class qB {
  constructor(appInfo, appCapabilities = {}) {
    this.appInfo = appInfo;
    this.appCapabilities = appCapabilities;
    this.handlers = new Map();
    this.pending = new Map();
    this.nextID = 1;
    this.resizeObserver = undefined;
    this.hostCapabilities = {};
  }

  set ontoolinput(handler) {
    this.handlers.set("ui/notifications/tool-input", handler);
  }

  set ontoolresult(handler) {
    this.handlers.set("ui/notifications/tool-result", handler);
  }

  set ontoolcancelled(handler) {
    this.handlers.set("ui/notifications/tool-cancelled", handler);
  }

  set onhostcontextchanged(handler) {
    this.handlers.set("ui/notifications/host-context-changed", handler);
  }

  getHostContext() {
    return this.hostContext;
  }

  getHostCapabilities() {
    return this.hostCapabilities || {};
  }

  openLink(params) {
    return this.request("ui/open-link", params);
  }

  callServerTool(params) {
    return this.request("tools/call", params);
  }

  updateModelContext(params) {
    return this.request("ui/update-model-context", params);
  }

  sendMessage(params) {
    return this.request("ui/message", params);
  }

  request(method, params) {
    const id = this.nextID++;
    const response = new Promise((resolve, reject) => this.pending.set(id, { resolve, reject }));
    window.parent.postMessage({ jsonrpc: "2.0", id, method, params }, "*");
    return response;
  }

  notify(method, params) {
    window.parent.postMessage({ jsonrpc: "2.0", method, params }, "*");
  }

  async connect() {
    window.addEventListener("message", event => this.receive(event));
    const initialized = await this.request("ui/initialize", {
      appInfo: this.appInfo,
      appCapabilities: this.appCapabilities,
      protocolVersion: "2025-11-21"
    });
    this.hostContext = initialized?.hostContext;
    this.hostCapabilities = initialized?.hostCapabilities || {};
    this.notify("ui/notifications/initialized");
    this.observeSize();
  }

  observeSize() {
    const root = document.documentElement;
    if (typeof ResizeObserver !== "function" || typeof root?.getBoundingClientRect !== "function") return;
    let scheduled = false;
    let width;
    let height;
    const report = () => {
      if (scheduled) return;
      scheduled = true;
      requestAnimationFrame(() => {
        scheduled = false;
        const nextWidth = Math.ceil(window.innerWidth);
        const nextHeight = Math.ceil(root.getBoundingClientRect().height);
        if (nextWidth === width && nextHeight === height) return;
        width = nextWidth;
        height = nextHeight;
        this.notify("ui/notifications/size-changed", { width, height });
      });
    };
    report();
    this.resizeObserver = new ResizeObserver(report);
    this.resizeObserver.observe(root);
    if (document.body) this.resizeObserver.observe(document.body);
  }

  receive(event) {
    if (event.source && event.source !== window.parent) return;
    const message = event.data;
    if (!message || message.jsonrpc !== "2.0") return;
    if (Object.hasOwn(message, "id") && message.method === "ui/resource-teardown") {
      this.resizeObserver?.disconnect();
      window.parent.postMessage({ jsonrpc: "2.0", id: message.id, result: {} }, "*");
      return;
    }
    if (Object.hasOwn(message, "id")) {
      const pending = this.pending.get(message.id);
      if (!pending) return;
      this.pending.delete(message.id);
      if (message.error) pending.reject(new Error(message.error.message || "Host request failed"));
      else pending.resolve(message.result);
      return;
    }
    if (message.method === "ui/notifications/tool-input") {
      const handler = this.handlers.get("ui/notifications/tool-input");
      if (handler) handler(message.params);
      return;
    }
    if (message.method === "ui/notifications/tool-result") {
      const handler = this.handlers.get("ui/notifications/tool-result");
      if (handler) handler(message.params);
      return;
    }
    if (message.method === "ui/notifications/tool-cancelled") {
      const handler = this.handlers.get("ui/notifications/tool-cancelled");
      if (handler) handler(message.params);
      return;
    }
    if (message.method === "ui/notifications/host-context-changed") {
      this.hostContext = { ...this.hostContext, ...message.params };
      const handler = this.handlers.get("ui/notifications/host-context-changed");
      if (handler) handler(message.params);
    }
  }
}
