"""
Agent 向量检索节点测试。

测试使用 FakeVectorStore，不访问真实 Chroma，
也不会调用真实 Embedding 或大模型服务。
"""

from agent.nodes.retrieve_context import retrieve_agent_context
from agent.schemas import AgentState


class FakeDocument:
    """
    模拟 LangChain Document。

    检索节点只依赖 page_content 和 metadata，
    因此测试不需要引入真实 LangChain Document。
    """

    def __init__(
        self,
        page_content: str,
        metadata: dict | None = None,
    ):
        self.page_content = page_content
        self.metadata = metadata or {}


class FakeVectorStore:
    """
    模拟 Chroma 向量数据库。

    similarity_search_with_score 是同步方法，
    用于验证节点能够在线程中执行同步检索。
    """

    def __init__(self, results):
        self.results = results
        self.received_query = None
        self.received_k = None

    def similarity_search_with_score(
        self,
        query: str,
        k: int,
    ):
        self.received_query = query
        self.received_k = k
        return self.results


async def test_retrieve_agent_context_keeps_relevant_documents():
    """
    检索节点应保留低于阈值的文档，
    并将内容、分数和 metadata 写入 AgentState。
    """
    vector_store = FakeVectorStore(
        results=[
            (
                FakeDocument(
                    page_content="导数表示函数的瞬时变化率。",
                    metadata={
                        "document_id": "book-001",
                        "chapter": "导数",
                        "page": 72,
                    },
                ),
                0.31,
            ),
            (
                FakeDocument(
                    page_content="这是相关性较低的内容。",
                    metadata={
                        "document_id": "book-002",
                    },
                ),
                0.92,
            ),
        ]
    )

    state = AgentState(
        username="student_a",
        question="什么是导数？",
    )

    result = await retrieve_agent_context(
        state=state,
        vector_store=vector_store,
        top_k=5,
        score_threshold=0.75,
    )

    assert result is state
    assert vector_store.received_query == "什么是导数？"
    assert vector_store.received_k == 5

    # 0.92 超过当前距离阈值，因此只保留第一条。
    assert len(result.retrieved_documents) == 1

    document = result.retrieved_documents[0]

    assert document.content == (
        "导数表示函数的瞬时变化率。"
    )
    assert document.score == 0.31
    assert document.metadata["document_id"] == "book-001"
    assert document.metadata["page"] == 72


async def test_retrieve_agent_context_returns_empty_list_when_no_match():
    """
    所有结果都超过阈值时，
    retrieved_documents 应为空列表。
    """
    vector_store = FakeVectorStore(
        results=[
            (
                FakeDocument(
                    page_content="不相关内容",
                ),
                0.95,
            )
        ]
    )

    state = AgentState(
        username="student_a",
        question="一个没有匹配资料的问题",
    )

    result = await retrieve_agent_context(
        state=state,
        vector_store=vector_store,
        score_threshold=0.75,
    )

    assert result.retrieved_documents == []


async def test_retrieve_agent_context_ignores_empty_documents():
    """
    即使分数满足阈值，空文档也不应进入 Agent 上下文。
    """
    vector_store = FakeVectorStore(
        results=[
            (
                FakeDocument(
                    page_content="",
                    metadata={
                        "document_id": "empty-document",
                    },
                ),
                0.20,
            )
        ]
    )

    state = AgentState(
        username="student_a",
        question="测试空文档",
    )

    result = await retrieve_agent_context(
        state=state,
        vector_store=vector_store,
    )

    assert result.retrieved_documents == []


async def test_retrieve_agent_context_handles_no_results():
    """
    向量数据库没有返回任何结果时，
    AgentState 应保存空列表而不是 None。
    """
    vector_store = FakeVectorStore(results=None)

    state = AgentState(
        username="student_a",
        question="没有检索结果",
    )

    result = await retrieve_agent_context(
        state=state,
        vector_store=vector_store,
    )

    assert result.retrieved_documents == []