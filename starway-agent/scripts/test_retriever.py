import os
from dotenv import load_dotenv
from langchain_community.embeddings import DashScopeEmbeddings
from langchain_community.vectorstores import Chroma

load_dotenv()
def test():
    db_path='D:/computer/project2/db/chroma_math_db'
    model=DashScopeEmbeddings(model='text-embedding-v4')
    db=Chroma(persist_directory=db_path,embedding_function=model)
    query='什么是加减消元法'
    docs=db.similarity_search(query=query,k=3)
    for index,doc in enumerate(docs):
        print(f'\n第{index+1}块数据')
        print(f'metadata:{doc.metadata}')
        print(f'content:{doc.page_content}')
        

if __name__ == '__main__':
    test()