# Physics Modeling 设计契约

## 1. 概述

Physics Modeling
模块负责将自然语言描述的物理问题转换为结构化的物理领域表示。

核心职责：

-   理解题目中的物理场景
-   识别关键物理量
-   选择适用的物理规律
-   建立变量之间的关系
-   在能力允许时生成可执行的计算表达式

Physics Modeling 不负责直接进行数值计算。

整体流程：

    用户问题
     ↓
    Physics Modeler（物理建模）
     ↓
    PhysicsModel（物理领域表示）
     ↓
    CalculationTask Adapter（计算任务转换）
     ↓
    Deterministic Solver（确定性计算）
     ↓
    Verification（结果验证）

## 2. PhysicsModel 状态定义

### 状态一：不存在物理模型

表现：

``` python
physics_model = None
```

含义：

-   非物理问题
-   不需要物理建模
-   当前无法建立可靠模型

允许进入 Math fallback（数学回退）。

------------------------------------------------------------------------

### 状态二：物理模型存在，但不可执行

表现：

``` python
physics_model != None
calculation_expression = None
```

含义：

系统已经理解物理问题，但当前 Runtime 不具备安全执行能力。

例如：

    500m / 2min

已经理解：

    v = s / t

但缺少单位转换能力。

行为：

安全停止。

禁止 blind fallback（盲目回退）。

------------------------------------------------------------------------

### 状态三：物理模型可执行

表现：

``` python
physics_model != None
calculation_expression != None
```

流程：

    PhysicsModel
     ↓
    CalculationTask
     ↓
    Deterministic Solver
     ↓
    Verification

## 3. 回退策略

### Math fallback（数学回退）

定义：

当没有有效 PhysicsModel，但存在可靠数学表示时，进入数学求解流程。

例如：

    x + 2 = 5

进入：

    Math Solver

------------------------------------------------------------------------

### Blind fallback（盲目回退）

定义：

不分析失败原因，仅因为某一步失败就强行切换路径。

禁止行为：

    PhysicsModel
     ↓
    计算失败
     ↓
    Math Solver

原因：

失败可能来自：

-   单位缺失
-   工具缺失
-   模型不完整
-   条件不足

而不是数学计算错误。

## 4. 设计原则

### 安全失败优先

优先：

    无法确定
     ↓
    明确失败

而不是：

    不确定
     ↓
    生成看似合理答案

### 领域理解与执行分离

PhysicsModel：

负责：

-   这个问题是什么
-   应该使用什么规律

CalculationTask：

负责：

-   如何执行确定性计算

### 状态必须表达真实含义

不要简单认为：

    None = 失败

不同状态需要不同处理。

## 5. 后续扩展方向

当前：

    单物理模型
     ↓
    单次计算
     ↓
    结果验证

未来：

    复杂问题
     ↓
    Problem Graph（问题结构图）
     ↓
    多个 PhysicsModel
     ↓
    多阶段 CalculationTask
     ↓
    动态执行

## 6. 已知限制

当前版本暂不支持：

-   多阶段复杂物理过程
-   自动单位转换
-   复杂公式搜索
-   图像物理题解析
-   多领域联合建模

## 总结

Physics Modeling 的目标不是让模型直接完成所有物理计算。

而是建立：

    自然语言问题
     ↓
    结构化物理理解
     ↓
    可靠数学执行
     ↓
    可验证结果

之间的稳定桥梁。

核心原则：

> 宁可明确失败，也不要产生不可解释的正确答案。
