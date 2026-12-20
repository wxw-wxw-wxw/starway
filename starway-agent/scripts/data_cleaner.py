import os
import re

def normalize_textbook_markdown(text):
    """
    通过正则匹配，将无层级的文本转化为带 # 的标准 Markdown
    针对人教版数学教材的特征进行了特殊调优
    """
    # 规则 1：匹配 "第十五章 二元一次方程组" 作为一级标题 (#)
    text = re.sub(r'^(第[一二三四五六七八九十百]+章\s+.*)$', r'# \1', text, flags=re.MULTILINE)
    
    # 规则 2：匹配 "15.3 二元一次方程组与实际问题", "习题 15.2", "复习题 16", "小 结" 作为二级标题 (##)
    text = re.sub(r'^(\d{1,2}\.\d{1,2}\s+.*)$', r'## \1', text, flags=re.MULTILINE)
    text = re.sub(r'^(习题\s*\d+\.\d+.*|复习题\s*\d+.*|小\s*结)$', r'## \1', text, flags=re.MULTILINE)
    
    # 规则 3：匹配 "例3", "复习巩固", "综合运用", "拓广探索", "练习", "思考", "探究 1" 作为三级标题 (###)
    # 注意：这里去除了可能被大模型加上的加粗符号 **
    text = re.sub(r'^\**((?:例\d+|复习巩固|综合运用|拓广探索|练习|思考|探究\s*\d+).*)\**$', r'### \1', text, flags=re.MULTILINE)

    text = re.sub(r'^人民教育出版社$', '', text, flags=re.MULTILINE)
    
    text = re.sub(r'^\d+\s*第[一二三四五六七八九十百]+章[^，。！？]*$', '', text, flags=re.MULTILINE)
    
    text = re.sub(r'^第[一二三四五六七八九十百]+章[^，。！？]*?\s*\d+$', '', text, flags=re.MULTILINE)
    # 压缩多余的空行
    text = re.sub(r'\n{3,}', '\n\n', text)
    
    return text.strip()

def save_data(content,page_num):

    md_path=f'data/clean_md/cleaned_textbook_page_{page_num}.md'

    try:
        with open(md_path,'w',encoding='utf-8') as md_file:
            md_file.write(content)

    except Exception as e:
        print(f'运行失败,原因:{str(e)}')

if __name__ == "__main__":
    # 测试一下，读取你刚才上传的 page_48
    test_file_path = "data/clean_md/" # 替换成你的实际路径
    before_clean='textbook_page_'
    for i in range(0,139):
        final_path=f'{test_file_path}{before_clean}{i}.md'
        print(final_path)
        if os.path.exists(final_path):
            with open(final_path, 'r', encoding='utf-8') as f:
                raw_content = f.read() 
            cleaned_md = normalize_textbook_markdown(raw_content)
            save_data(cleaned_md,i)
            print(f'文件{i}已保存成功')

        else:
            print(f"找不到文件{i}，请检查路径！")