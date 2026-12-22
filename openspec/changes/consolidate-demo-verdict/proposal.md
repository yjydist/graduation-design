## Why

Web 重复解释 B 钱包和 C 的商品事实, 容易产生相互矛盾的成交判断.

## What Changes

- 在演示服务端完成本轮证据关联与结论汇总, 复用钱包对报价与订单的检查.
- 保留运行归属与状态保护, 一键启动, 动态干预和取消.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `embedded-demo-console` 服务端提供本轮核对结果, 浏览器展示事实并隔离运行.

## Impact

影响演示运行器, Web 接口, 脚本和回归测试. 不增加部署依赖或改变 mise run demo.
