import os

def merge_markdowns():
    final_output_path='data/七下/full_math_book.md'
    path='data/七下/clean_md/cleaned_textbook_page_'
    merge_content=[]
    for i in range(0,139):
        final_path=f'{path}{i}.md'
        with open(final_path,'r',encoding='utf-8') as page:
            content=page.read()
            merge_content.append(content)
            print(f'第{i}页拼接成功')
    final_text='\n\n'.join(merge_content)
    with open(final_output_path,'w',encoding='utf-8') as f:
        f.write(final_text)
if __name__ =='__main__':
    merge_markdowns()