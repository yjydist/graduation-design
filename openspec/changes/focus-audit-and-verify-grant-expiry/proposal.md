## Why

实验反复遍历全部审计页. 现有风险实验没有直接展示 R4 的授权期限动态缩短.

## What Changes

- **BREAKING** 实验改用计数和定向查账. 无界面演练与 Exp-1 共享确定性采购.
- 在既有原子改派中按风险缩短新委托有效期, 增加父授权仍有效时的到期验证.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `direct-access-gateway` 按需读取原始审计.
- `reproducible-procurement-experiments` 定向查账与 R4 时间窗验证.
- `agent-tool-runtime` 签发时收缩替代委托期限.
- `authorization-registry` 链码拒绝改派时扩大被替换的授权.

## Impact

影响采购场景, 应用存储, 演练和实验明细. 不改公共授权语义与性能采样口径.
