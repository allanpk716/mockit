# 「改后再审」用附加标记表示,不新增裁决枚举值

两个月的真实数据里,17 条带批注的通过/选中约有 14 条其实在提修改要求,接入方分不清该直接实现还是改完再交审。需要第三种裁决:方向定了,但要改。

存储与 API 上它是 `decision=choose|approve` 加 `needs_changes=true`,而不是新的 decision 值。

## Considered Options

- 新增 `decision=revise`:语义最直白,但旧版 MCP 不认识这个值(ADR 0001 要求 serve 对旧 MCP 兼容),且 SQLite 的 CHECK 约束要求重建表。
- 让接入方自己从批注里判断:就是现状,实际判断不可靠。

## Consequences

- 旧版 MCP 读到的是"选中 + 批注",与原有行为一致,不会报错。
- 新版 MCP 的 get_review 对每种裁决都写出「下一步」,不让接入方自己推断。
- 改完之后仍是一条新提交(已审是终态不变),用 previous_id 指明上一轮。
