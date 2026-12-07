// E2E suite: codearts 思考档位 — 面板 ⇄ 后端（spec: .scratch/codearts-effort/spec.md）
//
// ## 本套件覆盖什么、不覆盖什么（分工是刻意的）
//
// 本目录的范式是「真 app.js + 真 daemon」，它能证明的是**面板与后端只有一个真相**：
// 用户在设置弹层里敲的那几个字段，原样变成后端配置并热生效，回读也一致。
//
// 上游语义（`reasoning_effort` 归一、`reasoning` 对象剥参、模型面宣告 `[low,high,max]`、
// 别名继承、关闭思考的哨兵串）**不在本套件**——那需要一台假上游并读它的出站 body，
// 已由 go 整机层覆盖：`bash scripts/e2e/codearts-effort.sh`。
// 两层合起来才是完整的一条链：go 层证明「codearts 请求到达上游时是 low/high/max」，
// 本套件证明「用户配的映射真的进了那条链」。
//
// ## 为什么本套件的 daemon **不接 codearts 账号**
//
// 接了账号会让 daemon 在启动后去 `snap-access.cn-north-4.myhuaweicloud.com` 拉目录
// （`codearts.Client.Base` 是包内常量，没有配置/环境变量注入点）。那是一次真实上游请求，
// 违反 AGENTS §0.1「能不打上游就不打」。而且 codearts 的上游基址注入**只有**
// `Client.Base` 这个包内测试口 —— Node 层没有它。
//
// 因此本套件用 **codearts 的模型 ID 字符串**驱动面板，但渠道本身不接入：
// 「思考强度」是哑管道（后端不校验模型是否存在、档位是否合法），用户完全可以在
// 模型未接入时先配好映射，等账号接进来就生效。这正是我们要验的那条面板路径。
// 档位小字（费率页 / 查找模型弹层）的渲染则用**自定义渠道声明档位**驱动——同一条
// `effort-tag` 代码路径，且自定义渠道是静态表、零上游请求（R66）。
//
// Run: node scripts/e2e/codearts-effort.mjs

import { createSuite } from "./lib/harness.mjs";

// 上游线值三档（spec §2.2）。刻意写成字面量：它同时是「面板显示什么」的期望值。
const EFFORTS = ["low", "high", "max"];
const CA_MODEL = "codearts/glm-5.3-flash";
const CA_ALIAS_LIKE = "developer"; // 别名恒为裸名（R129），面板里也当模型 ID 用

// 自定义渠道 fixture：零上游请求（静态表），但**声明**三档 ⇒ 走与 codearts 相同的渲染路径。
const DECLARED_CHANNEL = {
  name: "effprobe",
  base_url: "http://127.0.0.1:9/v1",
  models: [
    { id: "with-efforts", reasoning_efforts: EFFORTS, supports_reasoning: true },
    { id: "no-efforts" },
  ],
};

const cfg = () => ({ custom_channels: [DECLARED_CHANNEL] });

const suite = createSuite({ name: "codearts 思考档位 — panel ⇄ backend E2E" });

// ---------------------------------------------------------------------------
// US-P01 面板能显示「这个模型有哪三档」（与 /v1/models 同源的渲染路径）
// ---------------------------------------------------------------------------
suite.story("US-P01", "费率页与查找弹层显示上游声明的档位", async ({ p, be, check }) => {
  // 后端真相：/api/fees 的该渠道行带 reasoning_efforts（go 层已证明 codearts 行同样带，
  // 见 TestE2E_CAPanelFeesMirrorModelSurface；本套件验的是**渲染**这一段）。
  const fees = (await be.call("/api/fees")).data;
  const ch = (fees.channels || []).find((c) => c.channel === DECLARED_CHANNEL.name);
  check("费率接口里有该渠道分组", Boolean(ch), (fees.channels || []).map((c) => c.channel).join(","));
  const row = ch && ch.models.find((m) => m.model === "with-efforts");
  check(
    "该行带 reasoning_efforts=[low,high,max]",
    JSON.stringify((row && row.reasoning_efforts) || []) === JSON.stringify(EFFORTS),
    JSON.stringify(row && row.reasoning_efforts),
  );

  const html = p.feesHtml();
  check(`费率区渲染出档位小字 [${EFFORTS.join("·")}]`, html.includes(`[${EFFORTS.join("·")}]`));
  check("档位小字 title 说明可调档", html.includes("reasoning_effort"));
  // 未声明档位的模型不得出现档位标（不编造，R49）。
  const tags = (html.match(/class="effort-tag"/g) || []).length;
  check("档位标只出现在声明了档位的模型上", tags === 1, `tags=${tags}`);

  const rows = p.searchRows("with-efforts");
  const hit = rows.find((r) => r.mid === `${DECLARED_CHANNEL.name}/with-efforts`);
  check("查找弹层命中该模型", Boolean(hit), rows.map((r) => r.mid).join(","));
  check("查找弹层同样显示 low·high·max", Boolean(hit && hit.html.includes(EFFORTS.join("·"))), hit && hit.html);
  p.closeSearch();
}, { config: cfg() });

// ---------------------------------------------------------------------------
// US-P02 设置弹层「思考强度」区：给 codearts 模型加一条映射并保存
// ---------------------------------------------------------------------------
suite.story("US-P02", "思考强度区可保存 codearts 模型映射并热生效", async ({ p, be, check }) => {
  p.openSettings();
  check("设置弹层可见", !p.el("settingsOverlay").classList.contains("hidden"));

  const added = p.addEffortRule(CA_MODEL, "max");
  check("添加映射无报错", added.err === "", added.err);
  check("编辑态出现该映射", added.rules.some((r) => r.model === CA_MODEL && r.effort === "max"), JSON.stringify(added.rules));

  const saved = await p.saveEffort();
  check("保存无报错", saved.err === "", saved.err);
  check("保存后有成功提示", /已保存/.test(saved.toast), saved.toast);

  const disk = be.configOnDisk().reasoning_efforts || {};
  check("落盘配置含该映射", disk[CA_MODEL] === "max", JSON.stringify(disk));
  const st = await be.state();
  check("/api/state 回显该映射（面板下次打开就读它）", (st.reasoning_efforts || {})[CA_MODEL] === "max",
    JSON.stringify(st.reasoning_efforts));
  check("保存后「未保存」提示消失", p.effortDirty() !== "block", p.effortDirty() || "(none)");
}, { config: cfg() });

// ---------------------------------------------------------------------------
// US-P03 全局默认档（`*`）与模型级映射并存、回显不串行
// ---------------------------------------------------------------------------
suite.story("US-P03", "全局默认档与模型级映射并存且回显分离", async ({ p, be, check }) => {
  p.openSettings();
  p.setEffortGlobal("medium");
  p.addEffortRule(CA_MODEL, "max");
  const saved = await p.saveEffort();
  check("保存无报错", saved.err === "", saved.err);

  const disk = be.configOnDisk().reasoning_efforts || {};
  check("落盘含全局默认 *", disk["*"] === "medium", JSON.stringify(disk));
  check("落盘含模型级映射", disk[CA_MODEL] === "max", JSON.stringify(disk));

  p.close();
  p.openSettings();
  check("全局默认行回显 medium", p.effortGlobal() === "medium", p.effortGlobal());
  check("模型级列表只有一条且不含 *",
    p.effortRules().length === 1 && p.effortRules()[0].model === CA_MODEL,
    JSON.stringify(p.effortRules()));
}, { config: cfg() });

// ---------------------------------------------------------------------------
// US-P04 别名形态的裸名也能配（面板不校验模型是否存在，等人接进来就生效）
// ---------------------------------------------------------------------------
suite.story("US-P04", "裸名（别名形态）映射可保存", async ({ p, be, check }) => {
  p.openSettings();
  const added = p.addEffortRule(CA_ALIAS_LIKE, "high");
  check("裸名不被面板拦住", added.err === "", added.err);
  await p.saveEffort();

  const disk = be.configOnDisk().reasoning_efforts || {};
  check("落盘含裸名键", disk[CA_ALIAS_LIKE] === "high", JSON.stringify(disk));
  // 同一张表里 codearts 全路径与裸名互不覆盖（后端是哑管道，键就是客户端请求名）。
  p.addEffortRule(CA_MODEL, "low");
  await p.saveEffort();
  const disk2 = be.configOnDisk().reasoning_efforts || {};
  check("两个键并存", disk2[CA_ALIAS_LIKE] === "high" && disk2[CA_MODEL] === "low", JSON.stringify(disk2));
}, { config: cfg() });

// ---------------------------------------------------------------------------
// US-P05 删除映射后落盘同步（撤销干净）
// ---------------------------------------------------------------------------
suite.story("US-P05", "删除模型级映射后落盘同步", async ({ p, be, check }) => {
  p.openSettings();
  p.addEffortRule(CA_MODEL, "max");
  await p.saveEffort();
  check("先确认已落盘", (be.configOnDisk().reasoning_efforts || {})[CA_MODEL] === "max");

  check("映射卡片上有删除按钮", Boolean(p.el("effList").querySelector("[data-del-eff]")));
  p.deleteFirstEffortRule(); // app.js 在 #effList 上做事件委托
  check("删除后编辑态不再含该映射", !p.effortRules().some((r) => r.model === CA_MODEL), JSON.stringify(p.effortRules()));

  const saved = await p.saveEffort();
  check("保存无报错", saved.err === "", saved.err);
  check("落盘已无该映射", (be.configOnDisk().reasoning_efforts || {})[CA_MODEL] === undefined,
    JSON.stringify(be.configOnDisk().reasoning_efforts));
}, { config: cfg() });

// ---------------------------------------------------------------------------
// US-P06 非法输入拦在本地（不发请求、不落盘）
// ---------------------------------------------------------------------------
suite.story("US-P06", "非法映射被本地拦下且不落盘", async ({ p, be, check }) => {
  p.openSettings();
  const empty = p.addEffortRule("", "high");
  check("空模型 ID 被拒", empty.err.includes("模型ID"), empty.err);
  const glob = p.addEffortRule("*", "high");
  check("把 * 当模型级映射被拒（它只属于全局默认行）", glob.err.includes("全局默认"), glob.err);
  const noLevel = p.addEffortRule(CA_MODEL, "");
  check("空档位被拒", noLevel.err.includes("档位"), noLevel.err);
  p.addEffortRule(CA_MODEL, "low");
  const dup = p.addEffortRule(CA_MODEL, "max");
  check("同模型重复映射被拒", dup.err.includes("已有档位"), dup.err);
  check("编辑态只留第一条", dup.rules.filter((r) => r.model === CA_MODEL).length === 1, JSON.stringify(dup.rules));

  const disk = be.configOnDisk().reasoning_efforts || {};
  check("被拒的映射没有落盘", Object.keys(disk).length === 0, JSON.stringify(disk));
}, { config: cfg() });

// ---------------------------------------------------------------------------
// US-P07 改档位 = 删了重加，落盘只留一条（不留旧值）
// ---------------------------------------------------------------------------
suite.story("US-P07", "同一模型改档位只留一条映射", async ({ p, be, check }) => {
  p.openSettings();
  p.addEffortRule(CA_MODEL, "low");
  await p.saveEffort();
  check("先存 low", (be.configOnDisk().reasoning_efforts || {})[CA_MODEL] === "low");

  p.deleteFirstEffortRule();
  p.addEffortRule(CA_MODEL, "max");
  const saved = await p.saveEffort();
  check("保存无报错", saved.err === "", saved.err);

  const disk = be.configOnDisk().reasoning_efforts || {};
  check("落盘是新档位", disk[CA_MODEL] === "max", JSON.stringify(disk));
  check("该模型的键只有一个", Object.entries(disk).filter(([k]) => k === CA_MODEL).length === 1, JSON.stringify(disk));
  check("运行期状态跟随", ((await be.state()).reasoning_efforts || {})[CA_MODEL] === "max");
}, { config: cfg() });

// ---------------------------------------------------------------------------
// US-P08 改完立刻回读：面板重新打开读的是服务端态，不是本地残留
// ---------------------------------------------------------------------------
suite.story("US-P08", "重新打开设置读服务端态而非本地残留", async ({ p, be, check }) => {
  p.openSettings();
  p.addEffortRule(CA_MODEL, "max");
  await p.saveEffort();
  p.close();

  // 绕过面板直接改后端（模拟「另一个窗口/另一台设备改过」），再打开设置：
  // 面板必须显示新值——这正是 loadState → openSettings 的单一真相。
  await be.call("/api/config/reasoning_efforts", { efforts: { [CA_MODEL]: "low" } });
  await p.reloadState();
  p.openSettings();
  check("回显的是后端当前值 low", p.effortRules().some((r) => r.model === CA_MODEL && r.effort === "low"),
    JSON.stringify(p.effortRules()));
  check("本地不残留旧值 max", !p.effortRules().some((r) => r.effort === "max"), JSON.stringify(p.effortRules()));
}, { config: cfg() });

process.exitCode = await suite.run();
